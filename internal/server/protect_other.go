//go:build !windows

package server

// shortcut: without a system keychain the token relies on owner-only file
// permissions; add one before sharing the machine with untrusted users.
func protect(data []byte) ([]byte, error) { return data, nil }

func unprotect(data []byte) ([]byte, error) { return data, nil }
