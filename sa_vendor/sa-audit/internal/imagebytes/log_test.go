package imagebytes

import (
	"bytes"
	"testing"
)

type captureLogger struct {
	infos []string
	errs  []string
}

func (c *captureLogger) Infof(format string, _ ...any)  { c.infos = append(c.infos, format) }
func (c *captureLogger) Errorf(format string, _ ...any) { c.errs = append(c.errs, format) }

// 叶子化之后线上日志靠 SetLogger 注入的适配器承载。这条测试证明注入生效：
// 注入 capture、跑一条真实会打日志的路径（超阈值又解不开 → 一条 Errorf），
// 断言 capture 收到了。收不到就说明线上那些「[压缩]」「[转码]」日志会静默丢掉。
func TestSetLoggerRoutesLogs(t *testing.T) {
	prev := logger
	t.Cleanup(func() { logger = prev })

	cap := &captureLogger{}
	SetLogger(cap)

	// 超过 400KB 且不是能解码的图 → CompressImageBytes 打一条 Errorf。
	junk := bytes.Repeat([]byte{0x00}, MaxImageSize+1)
	CompressImageBytes(junk, "image/jpeg")

	if len(cap.errs) == 0 {
		t.Fatal("注入的 logger 没收到 Errorf——线上日志会丢")
	}

	// 传 nil 不能把已注入的实现清成 no-op（否则误调一次就把线上日志关了）。
	SetLogger(nil)
	if _, ok := logger.(*captureLogger); !ok {
		t.Error("SetLogger(nil) 不该覆盖已注入的 logger")
	}
}
