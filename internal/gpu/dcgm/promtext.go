// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// series is one line of a metrics page: a metric with its labels and value.
type series struct {
	name   string
	labels map[string]string
	value  float64
}

// parseMetrics reads a page in the Prometheus text format, which is what a
// DCGM exporter serves. Comments and blank lines are skipped. A timestamp
// after the value is ignored.
func parseMetrics(page []byte) ([]series, error) {
	var out []series
	sc := bufio.NewScanner(bytes.NewReader(page))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s, err := parseSeries(line)
		if err != nil {
			return nil, fmt.Errorf("metrics line %d: %w", n, err)
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read metrics: %w", err)
	}
	return out, nil
}

func parseSeries(line string) (series, error) {
	s := series{labels: map[string]string{}}

	end := strings.IndexAny(line, "{ \t")
	if end <= 0 {
		return s, fmt.Errorf("no metric name in %q", line)
	}
	s.name = line[:end]
	rest := line[end:]

	if strings.HasPrefix(rest, "{") {
		rest = rest[1:]
		for {
			rest = strings.TrimLeft(rest, " \t,")
			if strings.HasPrefix(rest, "}") {
				rest = rest[1:]
				break
			}
			eq := strings.Index(rest, "=")
			if eq <= 0 {
				return s, fmt.Errorf("bad label in %q", line)
			}
			key := strings.TrimSpace(rest[:eq])
			rest = strings.TrimLeft(rest[eq+1:], " \t")
			if !strings.HasPrefix(rest, `"`) {
				return s, fmt.Errorf("label %s has no quoted value in %q", key, line)
			}
			value, after, err := readQuoted(rest[1:])
			if err != nil {
				return s, fmt.Errorf("label %s in %q: %w", key, line, err)
			}
			s.labels[key] = value
			rest = after
		}
	}

	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return s, fmt.Errorf("no value in %q", line)
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return s, fmt.Errorf("value %q in %q is not a number", fields[0], line)
	}
	s.value = v
	return s, nil
}

// readQuoted reads a label value up to its closing quote, resolving the
// format's three escapes. It returns the value and what follows the quote.
func readQuoted(in string) (value, rest string, err error) {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		switch c := in[i]; c {
		case '"':
			return b.String(), in[i+1:], nil
		case '\\':
			i++
			if i == len(in) {
				return "", "", errors.New("value ends in a backslash")
			}
			if in[i] == 'n' {
				b.WriteByte('\n')
			} else { // \\ and \"
				b.WriteByte(in[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("value has no closing quote")
}
