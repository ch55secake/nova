package worker

const Protocol = 1

type Hello struct {
	Protocol int    `json:"protocol"`
	Platform string `json:"platform"`
}
