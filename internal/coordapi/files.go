package coordapi

const (
	FilePreviewLimit = 1 << 20
	FileChunkSize    = 96 << 10
	// Unknown-size downloads fit in one coordinator frame, before HTTP headers commit.
	FileUnknownSizeDownloadLimit = FilePreviewLimit
)

// FileRead requests a preview, or one download chunk when Offset is set.
type FileRead struct {
	Path   string `json:"path"`
	Offset *int64 `json:"offset,omitempty"`
}

type FileRevision struct {
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	ModifiedNS int64  `json:"modifiedNs"`
	ChangedNS  int64  `json:"changedNs"`
}

type FileContents struct {
	EOF      bool          `json:"eof,omitempty"`
	Whole    bool          `json:"whole,omitempty"`
	Revision *FileRevision `json:"revision,omitempty"`
	Size     int64         `json:"size"`
	Modified int64         `json:"modified"`
	Kind     string        `json:"kind,omitempty"`
	Media    string        `json:"media,omitempty"`
	Data     []byte        `json:"data,omitempty"`
	Error    string        `json:"error,omitempty"`
	Reason   string        `json:"reason,omitempty"`
}
