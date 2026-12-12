package plan

// 本文件是 OpenAI 兼容的请求消息结构，engine.buildRequest 用它拼请求体。

// 消息角色。
const (
	PromptRoleSystem = "system"
	PromptRoleUser   = "user"
)

// ChatMessage / ContentPart / ImageRef 是 OpenAI 兼容的 wire 结构。
type ChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type ContentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageRef `json:"image_url,omitempty"`
}

type ImageRef struct {
	URL string `json:"url"`
}
