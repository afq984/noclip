-- The last step of the conversation's file before this prompt was written, -1 if there was none.
-- The prompt's own row is above it. NULL if the file couldn't be read then.
ALTER TABLE agy_prompts ADD COLUMN above INTEGER CHECK (above >= -1);
