package main

import (
	"strconv"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func fileError(err error) wire.FileReply {
	code := "unreadable"
	switch err {
	case unix.ENOENT, unix.ENOTDIR:
		code = "gone"
	case unix.EPERM, unix.EACCES:
		code = "denied"
	case unix.ELOOP:
		code = "special"
	}
	return wire.FileReply{Error: code}
}

func (b *box) file(q wire.Request) wire.FileReply {
	if !q.ValidFile() {
		return wire.FileReply{Error: "invalid"}
	}
	for i := range b.fileSlots {
		if b.fileSlots[i].TryLock() {
			defer b.fileSlots[i].Unlock()
			return readFile(q)
		}
	}
	return wire.FileReply{Error: "busy"}
}

func pinFile(path string) (int, error) {
	return unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_MAGICLINKS,
	})
}

// Only reopen a descriptor we pinned and checked. Even if the name is
// replaced in between, we can't open a FIFO or a device.
func openPinned(pin int) (int, error) {
	return unix.Open("/proc/self/fd/"+strconv.Itoa(pin),
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
}

func readFile(q wire.Request) wire.FileReply {
	pin, err := pinFile(q.Path)
	if err != nil {
		return fileError(err)
	}
	defer unix.Close(pin)
	var held, before, after unix.Stat_t
	if err := unix.Fstat(pin, &held); err != nil {
		return fileError(err)
	}
	switch held.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return wire.FileReply{Error: "folder"}
	case unix.S_IFREG:
	default:
		return wire.FileReply{Error: "special"}
	}
	fd, err := openPinned(pin)
	if err != nil {
		return fileError(err)
	}
	defer unix.Close(fd)
	if err := unix.Fstat(fd, &before); err != nil {
		return fileError(err)
	}
	changed := wire.FileReply{Error: "changed"}
	if before.Mode&unix.S_IFMT != unix.S_IFREG || held.Dev != before.Dev || held.Ino != before.Ino ||
		before.Size < 0 || before.Size > 0 && q.Offset > before.Size {
		return changed
	}

	chunk := &wire.FileChunk{Offset: q.Offset, Size: before.Size, Device: before.Dev, Inode: before.Ino,
		ModifiedNS: before.Mtim.Nano(), ChangedNS: before.Ctim.Nano()}
	count := q.Count
	if before.Size > 0 {
		count = int(min(int64(count), before.Size-q.Offset))
	}
	data := make([]byte, count)
	for len(chunk.Data) < count {
		start := len(chunk.Data)
		n, err := unix.Pread(fd, data[start:], q.Offset+int64(start))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return fileError(err)
		}
		if n == 0 {
			if before.Size > 0 {
				return changed
			}
			chunk.EOF = true
			break
		}
		chunk.Data = data[:start+n]
	}
	if before.Size > 0 && q.Count > 0 {
		chunk.EOF = q.Offset+int64(count) == before.Size
	}
	if err := unix.Fstat(fd, &after); err != nil {
		return fileError(err)
	}
	if before.Dev != after.Dev || before.Ino != after.Ino || after.Size < before.Size ||
		after.Size == before.Size && (after.Mtim != before.Mtim || after.Ctim != before.Ctim) {
		return changed
	}
	chunk.Grew = after.Size > before.Size
	return wire.FileReply{Chunk: chunk}
}
