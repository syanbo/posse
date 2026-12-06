//go:build unix

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

func watchGoroutineDumpSignal(home string) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGUSR1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ch:
				DumpGoroutines(home, "SIGUSR1")
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
