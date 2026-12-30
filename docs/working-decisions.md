# Working decisions

For agents and their files, see [boxes](design/boxes.md), [messages](design/agent-messages.md)
and [conversations](design/api.md). See [the decisions](decisions.md) for the design goals.

## HTTPS through Tailscale Serve

Deploy the hub behind `tailscale serve` using an absolute Unix socket, created 0600
under a parent that is not group- or world-writable. This blocks direct connections
from other local accounts. A non-empty `tailscale_logins` list requires that socket
and an HTTPS public URL, and checks Serve's verified `Tailscale-User-Login` on every
request using ASCII case-insensitive comparison without normalization. It blocks
other accounts through the HTTPS name; same-machine and tagged-device requests lack
identity and receive 403. Pairing, signatures, Host and Origin checks still apply.
The Lit app requires a secure context before starting, including in mock mode, and
uses `crypto.randomUUID()` directly. See [deployment](build.md#deploy-behind-tailscale-serve).

## Hard transcript frame budgets

Transcript byte limits take precedence over turn boundaries: pages may begin mid-turn.
Count the full marshalled page plus the hub's measured routing envelope, with 64 KiB
for pages/watches and 20 KiB for fetched text. Always consume at least one row. Keep
oversized body previews fetchable with `More`; if row structure alone is too large,
use one notice with a handle for the entire JSON row. Scope agent metadata
to each page's calls and merge it in the client. Large diff fetches use paginated JSON
text. Read failures use shared recovery sentences and a connected app offers Dismiss.
