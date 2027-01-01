//go:build !unix

package iossim

import "os/exec"

func configureCommandGroup(_ *exec.Cmd) {}
