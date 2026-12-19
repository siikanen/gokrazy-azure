package main

import (
	"strings"
	"testing"
)

func TestFlags(t *testing.T) {
	if _, err := parseFlags([]string{"-endpoint", "https://x"}); err == nil || !strings.Contains(err.Error(), "-dcr") {
		t.Errorf("endpoint without dcr: err = %v", err)
	}
	if _, err := parseFlags([]string{"-endpoint", "https://x", "-dcr", "dcr-1"}); err == nil || !strings.Contains(err.Error(), "-stream") {
		t.Errorf("endpoint without stream: err = %v", err)
	}
	c, err := parseFlags([]string{"-endpoint", "https://x", "-dcr", "dcr-1", "-stream", "Custom-Test_CL"})
	if err != nil || c.stream != "Custom-Test_CL" || c.imds != "http://169.254.169.254" || c.clientID != "" {
		t.Errorf("defaults %+v err %v", c, err)
	}
}
