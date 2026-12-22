// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package configfile reads the YAML config file every wattplane program
// takes with -config. The rules are the same for all of them:
//
//   - The file holds everything the program is told at start-up. A flag
//     given on the command line wins over the file; a deployment uses the
//     file and no flags.
//   - A key the program does not know is an error, so a misspelt key is
//     not silently ignored.
//   - Durations are written like "2s" or "1m30s", and power in watts.
//   - A password can come from a file of its own, such as a mounted
//     Secret, or from the environment, so that the config file holds none.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Read reads the YAML file at path over out, a pointer to a struct that
// already holds the defaults. A key the file does not name keeps its
// default. An empty path reads nothing.
func Read(path string, out any) error {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config file: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	// An empty file is a file that names no key.
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	return nil
}

// ReadSecret reads a credential from a file, such as a mounted Secret,
// without the newline an editor leaves at its end.
func ReadSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}
