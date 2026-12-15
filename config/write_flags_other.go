//go:build !unix

package config

const configWriteFlags = 0

func checkFileSizeLimit(int) error { return nil }
