CREATE TABLE message_file_links (
    msg TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    occurrence INTEGER NOT NULL CHECK (occurrence >= 0),
    digest TEXT NOT NULL CHECK (length(digest) = 64),
    machine TEXT NOT NULL,
    path TEXT NOT NULL CHECK (substr(path, 1, 1) = '/'),
    line INTEGER NOT NULL DEFAULT 0,
    column_no INTEGER NOT NULL DEFAULT 0,
    end_line INTEGER NOT NULL DEFAULT 0,
    heading TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (msg, occurrence)
) WITHOUT ROWID;

CREATE TRIGGER wipe_message_file_links AFTER UPDATE OF body ON messages
WHEN NEW.body IS NULL
BEGIN
    DELETE FROM message_file_links WHERE msg = NEW.id;
END;
