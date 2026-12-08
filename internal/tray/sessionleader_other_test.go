//go:build !unix

package tray

func sessionLeader() bool { return false }
