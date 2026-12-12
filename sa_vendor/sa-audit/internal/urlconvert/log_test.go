package urlconvert

import "testing"

type captureLogger struct {
	infos []string
	errs  []string
}

func (c *captureLogger) Infof(format string, _ ...any)  { c.infos = append(c.infos, format) }
func (c *captureLogger) Errorf(format string, _ ...any) { c.errs = append(c.errs, format) }

// 叶子化之后线上日志靠 SetLogger 注入的适配器承载。这条测试证明注入生效：
// 注入 capture、走一条真实会打日志的路径（复合子类型 MIME 规范化 → 一条 Infof），
// 断言 capture 收到了。收不到就说明线上那些「[URL处理]」日志会静默丢掉。
func TestSetLoggerRoutesLogs(t *testing.T) {
	prev := logger
	t.Cleanup(func() { logger = prev })

	cap := &captureLogger{}
	SetLogger(cap)

	// text/base64.jpg → image/jpeg，命中 normaliseContentType 里那条 Infof。
	if got := normaliseContentType("text/base64.jpg", "http://x/a"); got != "image/jpeg" {
		t.Fatalf("规范化结果不对：%q", got)
	}

	if len(cap.infos) == 0 {
		t.Fatal("注入的 logger 没收到 Infof——线上日志会丢")
	}

	// 传 nil 不该把已注入的实现清成 no-op。
	SetLogger(nil)
	if _, ok := logger.(*captureLogger); !ok {
		t.Error("SetLogger(nil) 不该覆盖已注入的 logger")
	}
}
