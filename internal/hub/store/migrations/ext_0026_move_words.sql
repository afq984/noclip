-- The first words that the user wrote to the session an agent went on in, as far as a
-- name may have them: what History calls that conversation after the next /clear. NULL
-- until the user writes, and for moves saved before this.
ALTER TABLE agent_moves ADD COLUMN words TEXT;
