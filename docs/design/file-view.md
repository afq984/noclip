# File links in conversations

An agent can name a file in a message or tool call. A link opens a read-only view of the
current file. The app can show a line, a range or a Markdown heading. The file is checked
again when it is opened. The paths in a presented diff are labels only.

## Opening and downloading

For a Host preview the hub opens a regular file and reads up to 1 MiB plus one byte to check the limit. A file may end before its reported size.

Markdown opens as prose unless the link sets a line position. Text opens with line numbers. The view shows a window of up to 20,000 lines around the selected position. Each preview and chat message can render up to 20,000 Markdown table cells. It highlights the selected line or range and scrolls to it. Heading links scroll to the matching heading. The view's rows and Markdown blocks are all in the page, so copying, the browser's find and links to a line reach every one, but those away from the screen are not laid out (`content-visibility` on blocks of 200 rows or 100 Markdown blocks), so that writing in a long file takes no longer than in a short one. A Markdown list or table is one block however long it is. A presented change's rows stand in blocks the same way. A missing heading or line gets a note, and an absent file, stopped box, or read failure gets a reason. PNG, JPEG, GIF, and WebP within the preview limit use the same signed URL as their download. Downloads support SVG, other binary files, and large files with a known size.

The download URL uses the attachment token signer with a separate purpose and binds the box and path to the requesting device. It lasts ten minutes. While visible, the view renews the URL before it expires and backs off after failed renewals. Renewal resumes when the page becomes visible. Download uses the current URL directly and the hub checks device revocation when the browser uses it. The hub pulls one bounded chunk at a time and stops a transfer if the file's identity or revision changes between chunks. The hub ends a download at a verified EOF even when the file reports a larger size. Files that report size zero are read through EOF with a 1 MiB download cap. Preview and download responses carry `Cache-Control: no-store`.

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
