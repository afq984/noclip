-- The SHA-256 of the prompt's text as it was written, by which its row in the conversation's file
-- can be told from another's. NULL for one written before the hub kept it.
ALTER TABLE agy_prompts ADD COLUMN words BLOB CHECK (length(words) = 32);
