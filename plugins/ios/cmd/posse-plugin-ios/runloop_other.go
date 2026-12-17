//go:build !darwin

package main

func runMainRunLoop(stopCh <-chan struct{}) {
	<-stopCh
}

func stopMainRunLoop() {}
