# File links in chat

An agent can send a Markdown link to a file on its machine. The owner opens the link in a read-only view of the file at that moment. The hub stores the message and checked link records. File contents stay on the source machine until a device opens or downloads the file.

## Sending a link

Inline links, used reference links, local image sources, and file URL autolinks can identify files. Paths can be absolute, relative to the sending command's working directory, or start with `~/` for the command's home. File URLs need an absolute path and can use an empty authority or `localhost`. Angle brackets can enclose a destination with spaces.

A path can end in `:line`, `:line:column`, a line or range fragment such as `#L10-L20`, or a heading fragment. The parser splits the written delimiters before decoding percent escapes. A literal hash or question mark in a path can be written as `%23` or `%3F`. A written question mark reserves a query for future use and refuses the send today. Malformed escapes and control characters refuse the send.

Before opening a file or uploading an attachment, the CLI asks the hub whether the send, reply, or question goes to the owner. The hub can return a previously committed send with the same request ID at this step. Peer sends keep their usual delivery path.

For a new owner message, the command and coordinator each open the resolved path for nonblocking reading, check that it is a regular file, compare its device and inode, and close it. A refusal identifies the destination, working directory, attempted path, and reason. The command exits with code 2 so the agent can correct the link, name the path as text, or attach the file.

The message and its records commit together. Each record carries the machine, absolute path, and position. A digest binds it to the displayed source range and destination. Unchecked links appear as text with their destinations. Deleting the message clears the records.

## Opening and downloading

An authenticated paired device requests a file from its machine's coordinator through the hub. The coordinator allows four file reads at a time. It opens the path again, accepts regular files, and reads up to 1 MiB plus one byte to check the preview limit. Cancellation stops the next read when an in-flight system call returns. A request for a path still being read, as from a second download, or one that finds all four slots taken, waits its turn for up to 3 seconds and holds no slot meanwhile. The preview shows the bytes read when it reaches EOF ahead of the reported size. The coordinator's own read access determines which paths it can open.

Markdown opens as prose unless the link sets a line position. Text opens with line numbers. The view shows a window of up to 20,000 lines around the selected position. Each preview and chat message can render up to 20,000 Markdown table cells. It highlights the selected line or range and scrolls to it. Heading links scroll to the matching heading. The view's rows and Markdown blocks are all in the page, so copying, the browser's find and links to a line reach every one, but those away from the screen are not laid out (`content-visibility` on blocks of 200 rows or 100 Markdown blocks), so that writing in a long file takes no longer than in a short one. A Markdown list or table is one block however long it is. A presented change's rows stand in blocks the same way. A missing heading or line gets a note, and an absent file, offline machine, or read failure gets a reason. PNG, JPEG, GIF, and WebP within the preview limit use the same signed URL as their download. Downloads support SVG, other binary files, and large files with a known size.

The download URL uses the attachment token signer with a separate purpose and binds the machine and path to the requesting device. It lasts ten minutes. While visible, the view renews the URL before it expires and backs off after failed renewals. Renewal resumes when the page becomes visible. Download uses the current URL directly and the hub checks device revocation when the browser uses it. The hub pulls one bounded chunk at a time and stops a transfer if the file's identity or revision changes between chunks. The hub ends a download at a verified EOF even when the file reports a larger size. Files that report size zero are read through EOF with a 1 MiB download cap. Preview and download responses carry `Cache-Control: no-store`.

## A host agent's files

The same view shows what a host agent names in its conversation, read by the hub as the user it runs as, which is what
the agent runs as too: api.md §2.9, "Files a host agent names". Nothing is recorded, and nothing is loaded from the
web.

## Files in a box

The box resolves and reads its own files. The viewer, download name and comment list identify the box.
Pictures in answers and Read steps show the current file. Local links inside a Markdown preview stay text.
See [Files in a box](api.md) for the limits and the signed versions.

The viewer offers **Start box** when the box is stopped and shows a refused start's reason above the button.
A read never starts a box. The viewer shows **Needs a restart** or **Not confirmed** when the box needs
attention. If the box is listed as running but the read reports it offline, **Try again** asks for the file
again. Once the box is ready, waiting files and pictures open automatically. If it stops while a file is open,
the file and its comments stay visible and Download is disabled.
