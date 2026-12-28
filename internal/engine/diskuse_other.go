//go:build !(linux || darwin || freebsd)

package engine

import "io/fs"

func onDisk(fi fs.FileInfo) int64 { return fi.Size() }

func sameFS(string, string) bool { return true }
