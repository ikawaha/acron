//go:build !unix

package config

// SecureHome does nothing here: on Windows the modes of files are not the
// access control lists that protect them (a task of its own).
func (c *Config) SecureHome() ([]string, error) { return nil, nil }
