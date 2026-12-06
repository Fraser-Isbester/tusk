//go:build !windows

package config

// TrustViolation exposes trustViolation to the black-box specs so ownership,
// which cannot be faked without root, can still be exercised.
var TrustViolation = trustViolation
