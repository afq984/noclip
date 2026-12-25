-- The comments on files that a message to a host agent was sent with. words is
-- what the user typed, and said_sha the SHA-256 of the whole text that the agent
-- got, by which a page read from the session's file is matched.
CREATE TABLE send_comments(
	box TEXT NOT NULL, source TEXT NOT NULL, request_key TEXT NOT NULL,
	said_sha BLOB NOT NULL, words TEXT NOT NULL, comments TEXT NOT NULL,
	PRIMARY KEY(box,source,request_key));
CREATE INDEX send_comments_said ON send_comments(said_sha);
