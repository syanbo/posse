//go:build !darwin

package app

func lockSystemScreen() bool     { return false }
func isSystemScreenLocked() bool { return false }
