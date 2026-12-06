//go:build !windows

package agenthost

// os.CreateTemp creates the file with mode 0600.
func restrictSettingsFile(string) error { return nil }
