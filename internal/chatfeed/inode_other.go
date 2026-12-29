//go:build !unix

package chatfeed

import "os"

func fileInode(os.FileInfo) uint64 { return 0 }
