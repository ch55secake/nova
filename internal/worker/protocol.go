package worker

const Protocol = 1

type Hello struct {
	Protocol int    `json:"protocol"`
	Platform string `json:"platform"`
}

type Request struct {
	Protocol int      `json:"protocol"`
	Argv     []string `json:"argv"`
	Dir      string   `json:"dir"`
}

// Byte slices use JSON's base64 encoding so partial UTF-8 and binary output
// survive arbitrary chunk boundaries.
type Event struct {
	Type string `json:"type"`
	Data []byte `json:"data,omitempty"`
	Code int    `json:"code,omitempty"`
}
