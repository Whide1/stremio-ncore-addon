// Package videoname is a Go port of the subset of @ctrl/video-filename-parser
// (v5.14.2) used by the addon. Behaviour is checked against golden output
// produced by the JS library (testdata/golden.json).
package videoname

import (
	"strings"

	"github.com/dlclark/regexp2"
)

// Resolution is a parsed video resolution label.
type Resolution string

const (
	R2160P Resolution = "2160P"
	R1080P Resolution = "1080P"
	R720P  Resolution = "720P"
	R576P  Resolution = "576P"
	R540P  Resolution = "540P"
	R480P  Resolution = "480P"
	R360P  Resolution = "360P"
)

// jsRegexOptions mirrors a JS regex with the /i flag. The ECMAScript option
// gives JS semantics (ASCII-only \d, \w and \b) and is only allowed together
// with IgnoreCase, Multiline and Compiled, which is all that is needed here.
const jsRegexOptions = regexp2.ECMAScript | regexp2.IgnoreCase

func jsRegex(pattern string) *regexp2.Regexp {
	return regexp2.MustCompile(pattern, jsRegexOptions)
}

// jsRegexCaseSensitive mirrors a JS regex without flags.
func jsRegexCaseSensitive(pattern string) *regexp2.Regexp {
	return regexp2.MustCompile(pattern, regexp2.ECMAScript)
}

// exec returns the first match of re in s, or nil (JS regex.exec on a
// non-global regex).
func exec(re *regexp2.Regexp, s string) *regexp2.Match {
	m, err := re.FindStringMatch(s)
	if err != nil {
		return nil
	}
	return m
}

// groupValue returns the text of the named group, or "" when the group did
// not participate in the match.
func groupValue(m *regexp2.Match, name string) string {
	g := m.GroupByName(name)
	if g == nil || len(g.Captures) == 0 {
		return ""
	}
	return g.String()
}

// replaceFirst mirrors JS String.replace with a non-global regex.
func replaceFirst(re *regexp2.Regexp, s, replacement string) string {
	out, err := re.Replace(s, replacement, -1, 1)
	if err != nil {
		return s
	}
	return out
}

// replaceAll mirrors JS String.replace/replaceAll with a global regex.
func replaceAll(re *regexp2.Regexp, s, replacement string) string {
	out, err := re.Replace(s, replacement, -1, -1)
	if err != nil {
		return s
	}
	return out
}

// test reports whether re matches anywhere in s (JS regex.test on a non-global
// regex).
func test(re *regexp2.Regexp, s string) bool {
	ok, err := re.MatchString(s)
	return err == nil && ok
}

var resolutionPatterns = []struct {
	resolution Resolution
	re         *regexp2.Regexp
}{
	{R2160P, jsRegex(`2160p|3840x2160|4096x2160|4k[-_. ](?:UHD|HEVC|BD|H\.?265)|(?:UHD|HEVC|BD|H\.?265)[-_. ]4k|COMPLETE.UHD|UHD.COMPLETE`)},
	{R1080P, jsRegex(`(1080(i|p)|1920x1080|1440p|4kto1080p)(10bit)?`)},
	{R720P, jsRegex(`(720(i|p)|1280x720|960p)(10bit)?`)},
	{R576P, jsRegex(`576(i|p)`)},
	{R540P, jsRegex(`540(i|p)`)},
	{R480P, jsRegex(`480(i|p)|640x480|848x480`)},
	{R360P, jsRegex(`360p`)},
	{R1080P, jsRegex(`\bFHD\b`)},
	{R2160P, jsRegex(`\b4k\b`)},
}

// Source group patterns needed to decide whether the source is DVD
// (JS parseSource(title).includes(Source.DVD)).
var (
	dvdrExp = jsRegex(`\b(\d?x?M?DVD-?[R59])\b`)
	dvdExp  = jsRegex(`\b(DVD9?|DVDRip|DVTV|NTSC|PAL|xvidvd|DvDivX)\b`)
	scrExp  = jsRegex(`\b(SCR|SCREENER|DVDSCR|(DVD|WEB).?SCREENER)\b`)
)

var sourceNormalizer = strings.NewReplacer("_", " ", "[", " ", "]", " ")

func isDVDSource(title string) bool {
	normalized := strings.TrimSpace(sourceNormalizer.Replace(title))
	if test(dvdrExp, normalized) {
		return true
	}
	return test(dvdExp, normalized) && !test(scrExp, normalized)
}

// ParseResolution returns the resolution found in name, falling back to 480P
// for DVD sources. ok is false when no resolution can be determined.
func ParseResolution(name string) (Resolution, bool) {
	for _, p := range resolutionPatterns {
		if test(p.re, name) {
			return p.resolution, true
		}
	}
	if isDVDSource(name) {
		return R480P, true
	}
	return "", false
}
