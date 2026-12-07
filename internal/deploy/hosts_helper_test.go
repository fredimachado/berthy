package deploy

import "reflect"

// hostOf is the one-server cluster whose host is the test's engine fake. A nil engine, untyped or typed, has no hosts.
func hostOf(e any) Hosts {
	if e == nil || reflect.ValueOf(e).Kind() == reflect.Pointer && reflect.ValueOf(e).IsNil() {
		return nil
	}
	return OneServer("test", e.(Host))
}

// engineAndHost is a fake that embeds both scopes, so it can stand for a cluster and the host of its one server.
type engineAndHost interface {
	Engine
	Host
}
