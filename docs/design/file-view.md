# File links in chat

An agent can send a Markdown link to a file on its machine. The owner opens the link in a read-only view of the file at that moment. The hub stores the message and checked link records. File contents stay on the source machine until a device opens or downloads the file.

## Sending a link

Inline links, used reference links, local image sources, and file URL autolinks can identify files. Paths can be absolute, relative to the sending command's working directory, or start with `~/` for the command's home. File URLs need an absolute path and can use an empty authority or `localhost`. Angle brackets can enclose a destination with spaces.

A path can end in `:line`, `:line:column`, a line or range fragment such as `#L10-L20`, or a heading fragment. The parser splits the written delimiters before decoding percent escapes. A literal hash or question mark in a path can be written as `%23` or `%3F`. A written question mark reserves a query for future use and refuses the send today. Malformed escapes and control characters refuse the send.

Before opening a file or uploading an attachment, the CLI asks the hub whether the send, reply, or question goes to the owner. The hub can return a previously committed send with the same request ID at this step. Peer sends keep their usual delivery path.

For a new owner message, the command and coordinator each open the resolved path for nonblocking reading, check that it is a regular file, compare its device and inode, and close it. A refusal identifies the destination, working directory, attempted path, and reason. The command exits with code 2 so the agent can correct the link, name the path as text, or attach the file.

The message and its records commit together. Each record carries the machine, absolute path, and position. A digest binds it to the displayed source range and destination. Destinations, resolved paths, and headings that change under masking stay inert. Unchecked links appear as text with their destinations. Deleting the message clears the records.

## Opening and downloading

An authenticated paired device requests a file from its machine's coordinator through the hub. The coordinator opens the path again, accepts regular files, and reads up to 1 MiB plus one byte to check the preview limit. It returns the file's size and modification time with the result. The coordinator's own read access determines which paths it can open.

Markdown opens as prose unless the link sets a line position. Text opens with line numbers. The view shows a window of up to 20,000 lines around the selected position and caps Markdown table cells. It highlights the selected line or range and scrolls to it. Heading links scroll to the matching heading. A missing heading or line gets a note, and an absent file, offline machine, or read failure gets a reason. PNG, JPEG, GIF, and WebP within the preview limit use the same signed URL as their download. SVG, other binary files, and files over the limit can be downloaded.

The download URL uses the attachment token signer with a separate purpose and binds the machine and path to the requesting device. It lasts ten minutes. A download click requests a fresh URL, and the hub checks device revocation when the browser uses it. The hub pulls one bounded chunk at a time and stops a transfer if the file's identity or revision changes between chunks. Files that report size zero are read through EOF with a 1 MiB download cap. Preview and download responses carry `Cache-Control: no-store`.
