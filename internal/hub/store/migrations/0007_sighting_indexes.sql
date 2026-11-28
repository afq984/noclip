CREATE INDEX sightings_live_terminal ON sightings(machine, terminal) WHERE ended_at IS NULL;
CREATE INDEX sightings_machine_recent ON sightings(machine, last_seen_at DESC, conv_key);
