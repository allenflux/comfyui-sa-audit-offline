package plan

import "context"

// 引擎的重试日志走这个包级可注入出口，与 urlconvert / imagebytes 的叶子 logger 一个套路：
// 默认 no-op，服务启动时注入转发到服务日志的适配器（见 cmd/sa-audit）。
//
// 与 urlconvert/imagebytes 的 Logger 不同，本接口的方法带 ctx：用来把这行日志挂上请求 trace、
// 与同一请求的 HTTP 访问日志对上（见 logRetry 注释）。engine 只用到 Errorf，故接口只留这一个方法。
type EngineLogger interface {
	Errorf(ctx context.Context, format string, args ...any)
}

type nopEngineLogger struct{}

func (nopEngineLogger) Errorf(context.Context, string, ...any) {}

var engineLogger EngineLogger = nopEngineLogger{}

// SetEngineLogger 注入引擎日志实现。传 nil 忽略（保持当前实现），避免误注入把线上日志关掉。
func SetEngineLogger(l EngineLogger) {
	if l != nil {
		engineLogger = l
	}
}
