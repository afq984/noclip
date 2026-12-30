package coordapi

type SummariesParams struct {
	Keys []string `json:"keys"`
}
type Summary struct {
	Key         string `json:"key"`
	FirstPrompt string `json:"firstPrompt"`
	Prompts     int    `json:"prompts"`
	LastTS      int64  `json:"lastTs"`
	State       string `json:"state"`
}
type SummariesResult struct {
	Items []Summary `json:"items"`
}
