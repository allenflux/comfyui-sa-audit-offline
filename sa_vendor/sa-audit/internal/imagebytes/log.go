package imagebytes

// 本包是叶子包，不依赖任何日志框架：日志走这个包级可注入出口。
//
// 默认是 no-op：单跑本包（含测试）时不打日志。服务启动时用 SetLogger 注入一个
// 转发到服务日志的适配器（见 cmd/sa-audit），线上日志一条都不少。

// Logger 是本包的日志出口，方法签名对齐 logx.Infof / logx.Errorf。
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

var logger Logger = nopLogger{}

// SetLogger 注入日志实现。传 nil 忽略（保持当前实现），避免误注入把线上日志关掉。
func SetLogger(l Logger) {
	if l != nil {
		logger = l
	}
}
