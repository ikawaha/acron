//go:build !unix && !windows

package config

// SecureHome does nothing on the systems that are neither Unix nor Windows.
func (c *Config) SecureHome() ([]string, error) { return nil, nil }
