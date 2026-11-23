package agentwire

type ChatOption struct {
	Label string `json:"label"`
	Hint  string `json:"hint,omitempty"`
}

type ChatQuestion struct {
	Options   []ChatOption `json:"options,omitempty"`
	Question  string       `json:"question"`
	Multi     bool         `json:"multiSelect,omitempty"`
	AllowText bool         `json:"allowText"`
	State     string       `json:"state"`
	Closed    string       `json:"closed,omitempty"`
	Answer    *ChatAnswer  `json:"answer,omitempty"`
}

type ChatAnswer struct {
	To     string   `json:"to"`
	Picks  []int    `json:"picks"`
	Labels []string `json:"labels"`
	Text   string   `json:"text,omitempty"`
	By     Answerer `json:"by"`
	At     int64    `json:"at"`
}

type Answerer struct {
	Device string `json:"device"`
	Name   string `json:"name"`
}

type LastText struct {
	Key   string `json:"key"`
	Event string `json:"event"`
}

type File struct {
	Blob   string `json:"blob,omitempty"`
	Path   string `json:"path,omitempty"`
	Name   string `json:"name"`
	Media  string `json:"media"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Frames int    `json:"frames,omitempty"`
}

type BlobPut struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type BlobData struct {
	Blob string `json:"blob"`
	Off  int64  `json:"off"`
	Data []byte `json:"data"`
}

const BlobChunk = 96 << 10

type BlobReady struct {
	Blob  string `json:"blob"`
	Chunk int    `json:"chunk"`
}

type FileChunk struct {
	Term string `json:"term"`
	Msg  string `json:"msg"`
	Ord  int    `json:"ord"`
	File File   `json:"file"`
	Off  int64  `json:"off"`
	Data []byte `json:"data"`
	Last bool   `json:"last"`
}
