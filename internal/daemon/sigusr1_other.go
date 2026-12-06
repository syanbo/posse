//go:build !unix

package daemon

func watchGoroutineDumpSignal(string) func() { return func() {} }
