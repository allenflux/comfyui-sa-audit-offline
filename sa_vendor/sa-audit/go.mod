module github.com/allenflux/comfyui-sa-audit-offline/sa-audit

// 写到次版本即可，不锁 patch：Dockerfile 用的是 golang:1.26-alpine 这种滚动 tag。
go 1.26

require (
	github.com/gabriel-vasile/mimetype v1.4.15
	golang.org/x/image v0.45.0
)
