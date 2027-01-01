package store

import (
	"context"
	"database/sql"
)

// Numbered additions to the hub's own tables. Each has a marker in meta and
// leaves user_version alone, so the last good hub can still open the store.
var extensions = []struct{ marker, file string }{
	{"notify_questions", "migrations/ext_0001_notify_questions.sql"},
	{"notify_turns", "migrations/ext_0002_notify_turns.sql"},
	{"elsewhere_said", "migrations/ext_0003_elsewhere_said.sql"},
	{"run_starts", "migrations/ext_0004_run_starts.sql"},
	{"send_files", "migrations/ext_0005_send_files.sql"},
	{"agent_models", "migrations/ext_0006_agent_models.sql"},
	{"agent_choices", "migrations/ext_0007_agent_choices.sql"},
	{"agent_moves", "migrations/ext_0008_agent_moves.sql"},
	{"agent_clears", "migrations/ext_0009_agent_clears.sql"},
	{"agent_names", "migrations/ext_0010_agent_names.sql"},
	{"agent_commands", "migrations/ext_0011_agent_commands.sql"},
	{"send_comments", "migrations/ext_0012_send_comments.sql"},
	{"agent_starts", "migrations/ext_0013_agent_starts.sql"},
	{"harness_models", "migrations/ext_0014_harness_models.sql"},
	{"agy_prompts", "migrations/ext_0015_agy_prompts.sql"},
	{"turn_models", "migrations/ext_0016_turn_models.sql"},
	{"agy_questions", "migrations/ext_0017_agy_questions.sql"},
	{"agy_prompts_above", "migrations/ext_0018_agy_prompts_above.sql"},
	{"agy_prompts_words", "migrations/ext_0019_agy_prompts_words.sql"},
	{"login_rejections", "migrations/ext_0020_login_rejections.sql"},
	{"login_copies", "migrations/ext_0021_login_copies.sql"},
	{"codex_commands", "migrations/ext_0022_codex_commands.sql"},
	{"presented_changes", "migrations/ext_0023_presented_changes.sql"},
	{"bind_asks", "migrations/ext_0024_bind_asks.sql"},
	{"agent_removals", "migrations/ext_0025_agent_removals.sql"},
	{"move_words", "migrations/ext_0026_move_words.sql"},
	{"harness_lists", "migrations/ext_0027_harness_lists.sql"},
}

func (s *Store) migrateExtensions() error {
	ctx := context.Background()
	return s.Tx(ctx, func(c *sql.Conn) error {
		for _, x := range extensions {
			var done int
			if err := c.QueryRowContext(ctx, "SELECT count(*) FROM meta WHERE k=?", x.marker).Scan(&done); err != nil {
				return err
			}
			if done > 0 {
				continue
			}
			b, err := schema.ReadFile(x.file)
			if err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, string(b)); err != nil {
				return err
			}
			if err := c.QueryRowContext(ctx, "INSERT INTO meta(k,v) VALUES(?,'1') RETURNING 1", x.marker).Scan(&done); err != nil {
				return err
			}
		}
		return nil
	})
}
