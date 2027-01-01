// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command docscheck is make docs-check. It reads the README, the five
// files beside it, the example's README and every page of docs/, and fails
// when:
//
//   - a link leads to a file or a heading that is not there;
//   - a picture is named that is not in docs/img/;
//   - a page of docs/ holds more words than its budget;
//   - a page of docs/ is missing from the index, docs/README.md, or docs/
//     holds a file that is not a page, the index, a picture or a page of
//     docs/dev/;
//   - a page holds one of the words the docs do not use;
//   - a file outside docs/ names a page of docs/ that is not there.
//
// It uses the standard library only and reads nothing outside the
// repository. Run it from the repository's root.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// _budgets is the most words each page of docs/ may hold, tables and code
// included, counted as wc -w counts them. A page with 0 came finished and
// has no budget. A page of docs/ that is not here fails the check.
var _budgets = map[string]int{
	"quick-start.md":           700,
	"concepts.md":              0,
	"rack-room-venue.md":       900,
	"ev-charging.md":           1400,
	"charging-site-numbers.md": 0,
	"solar-battery.md":         1700,
	"live.md":                  1500,
	"evcc.md":                  1300,
	"external-cap.md":          1250,
	"console.md":               3950,
	"install.md":               3200,
	"report.md":                1400,
	"datasets.md":              1600,
	"architecture.md":          2050,
	"configuration.md":         3300,
	"settings.md":              6950,
	"simulator.md":             1800,
}

// _top are the files read beside the pages of docs/.
var _top = []string{
	"README.md", "CONTRIBUTING.md", "MAINTAINERS.md", "SECURITY.md", "LICENSING.md", "THIRD_PARTY.md",
	"examples/ems/README.md",
}

// _words are the words no page holds, each with why. They are written in
// two halves so that a search of the tree for them does not find this
// file. docs/dev/ is not searched.
var _words = []struct {
	re  *regexp.Regexp
	why string
}{
	{word(`use ` + `case \d`), "a plan that is not in the repository"},
	{word(`mile` + `stone`), "a plan that is not in the repository"},
	{word(`pha` + `se \d`), "a plan that is not in the repository"},
	{word(`step ` + `0`), "a plan that is not in the repository"},
	{word(`road` + `map`), "a plan that is not in the repository"},
	{word(`product ` + `vision`), "a plan that is not in the repository"},
	{word(`pi` + `lot`), "a plan that is not in the repository"},
	{word(`not ` + `built`), "how far along the software is"},
	{word(`working ` + `today`), "how far along the software is"},
	{word(`built ` + `so far`), "how far along the software is"},
	{word(`propri` + `etary`), "how far along the software is"},
	{regexp.MustCompile(`(?i)wattplane\.` + `example`), "a placeholder"},
	{regexp.MustCompile(`(?i)<regi` + `stry>`), "a placeholder"},
	{word(`bench` + `marks?`), "nothing is published as one"},
	{word(`to be ` + `measured`), "a number is measured, simulated or chosen"},
	{word(`power ` + `engineer`), "a number is measured, simulated or chosen"},
	{word(`working ` + `values?`), "say \"chosen\""},
	{word(`before any ` + `real site`), "a plan"},
	{word(`before a ` + `real site`), "a plan"},
	{word(`still to ` + `come`), "a plan"},
}

func word(s string) *regexp.Regexp { return regexp.MustCompile(`(?i)\b` + s + `\b`) }

var (
	_mdLink   = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	_htmlLink = regexp.MustCompile(`(?:href|src|srcset)="([^"]+)"`)
	_heading  = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	_picture  = regexp.MustCompile(`(?i)\.(svg|png|jpe?g|gif|webp)$`)
	_docsPage = regexp.MustCompile(`\bdocs/([A-Za-z0-9_/-]+\.md)\b`)
	_slugDrop = regexp.MustCompile(`[^\p{L}\p{N} _-]`)
	_mdInline = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

func main() {
	problems, err := check(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "docs-check:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "docs-check:", p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "docs-check: %d problems\n", len(problems))
		os.Exit(1)
	}
}

// check reads the repository at root and returns what is wrong with its
// pages, in the order found.
func check(root string) ([]string, error) {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	pages, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		return nil, err
	}
	dev, err := filepath.Glob(filepath.Join(root, "docs", "dev", "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(pages)

	var files []string
	for _, f := range _top {
		files = append(files, filepath.Join(root, f))
	}
	files = append(files, pages...)
	files = append(files, dev...)

	slugs := map[string]map[string]bool{}
	headings := func(file string) (map[string]bool, error) {
		if s, ok := slugs[file]; ok {
			return s, nil
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		s := headingSlugs(string(b))
		slugs[file] = s
		return s, nil
	}

	// What docs/ holds.
	entries, err := os.ReadDir(filepath.Join(root, "docs"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		_, page := _budgets[name]
		switch {
		case e.IsDir() && (name == "img" || name == "dev"), name == "README.md", page:
		default:
			add("docs/%s is not a page with a budget, the index, img/ or dev/", name)
		}
	}
	for name := range _budgets {
		if _, err := os.Stat(filepath.Join(root, "docs", name)); err != nil {
			add("docs/%s is not there", name)
		}
	}

	index, err := os.ReadFile(filepath.Join(root, "docs", "README.md"))
	if err != nil {
		return nil, err
	}

	for _, file := range files {
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			add("%s is not there", rel(root, file))
			continue
		}
		if err != nil {
			return nil, err
		}
		text := string(b)
		name := rel(root, file)
		inDocs := filepath.Dir(file) == filepath.Join(root, "docs")
		inDev := filepath.Dir(file) == filepath.Join(root, "docs", "dev")

		// Budget and index.
		if inDocs && filepath.Base(file) != "README.md" {
			base := filepath.Base(file)
			if budget := _budgets[base]; budget > 0 {
				if n := len(strings.Fields(text)); n > budget {
					add("%s holds %d words, over its budget of %d", name, n, budget)
				}
			}
			if !strings.Contains(string(index), "]("+base+")") {
				add("%s is missing from the index, docs/README.md", name)
			}
		}

		// Words.
		if !inDev {
			for i, line := range strings.Split(text, "\n") {
				for _, w := range _words {
					if m := w.re.FindString(line); m != "" {
						add("%s:%d says %q: %s", name, i+1, m, w.why)
					}
				}
			}
		}

		// Links and pictures.
		for _, l := range links(text) {
			target := l.target
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			p, frag, _ := strings.Cut(target, "#")
			dest := file
			if p != "" {
				dest = filepath.Join(filepath.Dir(file), filepath.FromSlash(p))
			}
			info, err := os.Stat(dest)
			if err != nil {
				add("%s:%d links to %s, which is not there", name, l.line, target)
				continue
			}
			if _picture.MatchString(p) {
				if filepath.Dir(dest) != filepath.Join(root, "docs", "img") {
					add("%s:%d names the picture %s, which is not in docs/img/", name, l.line, target)
				}
				continue
			}
			if frag == "" || info.IsDir() || !strings.HasSuffix(dest, ".md") {
				continue
			}
			s, err := headings(dest)
			if err != nil {
				return nil, err
			}
			if !s[frag] {
				add("%s:%d links to %s, and %s has no such heading", name, l.line, target, rel(root, dest))
			}
		}
	}

	// Pages named from outside docs/.
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := rel(root, p)
		if d.IsDir() {
			switch name {
			case ".git", "bin", "out", "docs", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(p) {
		case ".go", ".sh", ".yaml", ".yml", ".tpl", ".txt", ".proto", ".py", ".html", ".env", "":
		default:
			return nil
		}
		if info, err := d.Info(); err != nil || info.Size() > 2<<20 {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, m := range _docsPage.FindAllStringSubmatch(line, -1) {
				if strings.Contains(line, "blob/main/docs/") {
					continue
				}
				if _, err := os.Stat(filepath.Join(root, "docs", filepath.FromSlash(m[1]))); err != nil {
					add("%s:%d names docs/%s, which is not there", name, i+1, m[1])
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return problems, nil
}

type link struct {
	target string
	line   int
}

// links returns every link and picture of a Markdown text, with the line
// it is on. What is inside a fenced code block or a code span is no link.
func links(text string) []link {
	var out []link
	fenced := false
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		line = stripCode(line)
		for _, m := range _mdLink.FindAllStringSubmatch(line, -1) {
			out = append(out, link{strings.Trim(m[1], "<>"), i + 1})
		}
		for _, m := range _htmlLink.FindAllStringSubmatch(line, -1) {
			for _, part := range strings.Split(m[1], ",") {
				if f := strings.Fields(part); len(f) > 0 {
					out = append(out, link{f[0], i + 1})
				}
			}
		}
	}
	return out
}

// stripCode blanks the code spans of a line.
func stripCode(line string) string {
	var b strings.Builder
	in := false
	for _, r := range line {
		if r == '`' {
			in = !in
			b.WriteRune(' ')
			continue
		}
		if in {
			b.WriteRune(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// headingSlugs returns the anchors of a Markdown text's headings, as
// GitHub makes them: small letters, punctuation dropped, a hyphen for each
// space, and -1, -2 after a heading that repeats.
func headingSlugs(text string) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		m := _heading.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := _mdInline.ReplaceAllString(m[2], "$1")
		title = strings.NewReplacer("`", "", "*", "").Replace(title)
		slug := strings.ReplaceAll(_slugDrop.ReplaceAllString(strings.ToLower(title), ""), " ", "-")
		if n := seen[slug]; n > 0 {
			out[fmt.Sprintf("%s-%d", slug, n)] = true
		} else {
			out[slug] = true
		}
		seen[slug]++
	}
	return out
}

func rel(root, file string) string {
	r, err := filepath.Rel(root, file)
	if err != nil {
		return file
	}
	return path.Clean(filepath.ToSlash(r))
}
