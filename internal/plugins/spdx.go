package plugins

import (
	"fmt"
	"strings"
)

// spdxLicenses is the SPDX License List subset this host accepts (identifiers as published
// at spdx.org/licenses, OSI-approved or common open licences). An identifier outside the list
// is refused rather than guessed; extend the list in a reviewed change when a plugin needs one.
var spdxLicenses = toSet(
	"0BSD", "AFL-3.0", "AGPL-3.0-only", "AGPL-3.0-or-later", "Apache-1.1", "Apache-2.0", "APSL-2.0", "Artistic-2.0",
	"BlueOak-1.0.0", "BSD-1-Clause", "BSD-2-Clause", "BSD-2-Clause-Patent", "BSD-3-Clause", "BSD-3-Clause-Clear", "BSD-4-Clause",
	"BSL-1.0", "CC-BY-4.0", "CC-BY-SA-4.0", "CC0-1.0", "CDDL-1.0", "CDDL-1.1", "CECILL-2.1", "CPL-1.0", "ECL-2.0", "EFL-2.0",
	"EPL-1.0", "EPL-2.0", "EUPL-1.1", "EUPL-1.2", "GPL-2.0-only", "GPL-2.0-or-later", "GPL-3.0-only", "GPL-3.0-or-later",
	"ISC", "LGPL-2.0-only", "LGPL-2.0-or-later", "LGPL-2.1-only", "LGPL-2.1-or-later", "LGPL-3.0-only", "LGPL-3.0-or-later",
	"LPL-1.02", "MIT", "MIT-0", "MPL-1.1", "MPL-2.0", "MPL-2.0-no-copyleft-exception", "MS-PL", "MS-RL", "MulanPSL-2.0",
	"NCSA", "OFL-1.1", "OSL-3.0", "PostgreSQL", "PSF-2.0", "Python-2.0", "Ruby", "UPL-1.0", "Unicode-3.0", "Unlicense",
	"W3C", "WTFPL", "X11", "Zlib", "ZPL-2.0", "ZPL-2.1",
)

// spdxExceptions are the accepted WITH exceptions.
var spdxExceptions = toSet(
	"Autoconf-exception-3.0", "Bison-exception-2.2", "Classpath-exception-2.0", "GCC-exception-3.1", "LLVM-exception",
	"OpenJDK-assembly-exception-1.0", "Qt-LGPL-exception-1.1", "Universal-FOSS-exception-1.0",
)

func toSet(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[strings.ToLower(x)] = true
	}
	return m
}

// ValidateSPDX parses an SPDX license expression (SPDX spec Annex D): license ids, optional
// "+", "WITH <exception>", "AND"/"OR" and parentheses. Every id must be on the accepted list.
func ValidateSPDX(expr string) error {
	if strings.TrimSpace(expr) == "" || len(expr) > 200 {
		return fmt.Errorf("an SPDX license expression is required")
	}
	p := &spdxParser{toks: spdxTokens(expr)}
	if err := p.or(); err != nil {
		return err
	}
	if p.i != len(p.toks) {
		return fmt.Errorf("unexpected %q", p.toks[p.i])
	}
	return nil
}

func spdxTokens(s string) []string {
	var out []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch r {
		case '(', ')':
			flush()
			out = append(out, string(r))
		case ' ', '\t':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

type spdxParser struct {
	toks []string
	i    int
}

func (p *spdxParser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return ""
}

func (p *spdxParser) or() error {
	if err := p.and(); err != nil {
		return err
	}
	for strings.EqualFold(p.peek(), "OR") {
		p.i++
		if err := p.and(); err != nil {
			return err
		}
	}
	return nil
}

func (p *spdxParser) and() error {
	if err := p.term(); err != nil {
		return err
	}
	for strings.EqualFold(p.peek(), "AND") {
		p.i++
		if err := p.term(); err != nil {
			return err
		}
	}
	return nil
}

func (p *spdxParser) term() error {
	t := p.peek()
	switch {
	case t == "":
		return fmt.Errorf("incomplete expression")
	case t == "(":
		p.i++
		if err := p.or(); err != nil {
			return err
		}
		if p.peek() != ")" {
			return fmt.Errorf("missing )")
		}
		p.i++
		return nil
	}
	p.i++
	id := strings.TrimSuffix(t, "+")
	if !spdxLicenses[strings.ToLower(id)] {
		return fmt.Errorf("%q is not an accepted SPDX license identifier", t)
	}
	if strings.EqualFold(p.peek(), "WITH") {
		p.i++
		ex := p.peek()
		if !spdxExceptions[strings.ToLower(ex)] {
			return fmt.Errorf("%q is not an accepted SPDX license exception", ex)
		}
		p.i++
	}
	return nil
}
