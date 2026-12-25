//go:build !windows

package main

// On POSIX systems validateRoot compares filepath.EvalSymlinks with the
// cleaned absolute path, which already resolves every symlink in the path.
func isReparsePoint(string) (bool, error) { return false, nil }
