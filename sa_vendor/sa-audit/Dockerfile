# sa-audit：内容审核服务。纯 Go，不占 GPU；ffmpeg 给视频抽帧和少见图片格式转码用。
FROM golang:1.26-alpine AS builder

# 单测里有 ffmpeg 抽帧 / 转码用例，构建期跑测试要它。
RUN apk add --no-cache ffmpeg

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# 测试挂了镜像就构建不出来，旧版本原地不动。
RUN go test ./...
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sa-audit ./cmd/sa-audit

FROM alpine:3.21
RUN apk add --no-cache tzdata ca-certificates ffmpeg
RUN adduser -D -u 10001 saaudit
COPY --from=builder /out/sa-audit /app/sa-audit
USER saaudit
ENV TZ=Asia/Shanghai
EXPOSE 50030
ENTRYPOINT ["/app/sa-audit"]
