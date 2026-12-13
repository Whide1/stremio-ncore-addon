package playback

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

// RangeError is a Range header ParseRange rejects. It unwraps to a 416
// *httpx.Error with the TS message; the handler also sends ContentRange as
// the Content-Range header, like TS's throwRangeError.
type RangeError struct {
	Size int64
	Err  *httpx.Error
}

func (e *RangeError) Error() string { return e.Err.Message }
func (e *RangeError) Unwrap() error { return e.Err }

// ContentRange is the Content-Range header value of the 416 response.
func (e *RangeError) ContentRange() string {
	return "bytes */" + strconv.FormatInt(e.Size, 10)
}

func rangeError(msg string, size int64) *RangeError {
	return &RangeError{Size: size, Err: httpx.Errorf(http.StatusRequestedRangeNotSatisfiable, "%s", msg)}
}

type byteRange struct{ start, end int64 }

// ParseRange is the TS server's parseRangeHeader: an empty header means
// "bytes=0-"; the header is parsed like npm range-parser 2's parse (the unit
// before '=' is not checked), and the first of its combineRanges result is
// returned. Errors are *RangeError.
func ParseRange(header string, size int64) (start, end int64, err error) {
	if header == "" {
		header = "bytes=0-"
	}
	code, ranges := parseRanges(size, header)
	if code&1 != 0 {
		return 0, 0, rangeError("Malformed range header", size)
	}
	if len(ranges) == 0 {
		if code == 2 || code == 3 {
			return 0, 0, rangeError("Unsatisfiable range header", size)
		}
		return 0, 0, rangeError("No valid ranges found in range header", size)
	}
	r := combineRanges(ranges)[0]
	return r.start, r.end, nil
}

// parseRanges ports range-parser 2.0.0's parse. code has bit 1 set for a
// malformed element and bit 2 for an unsatisfiable one; ranges holds the
// satisfiable ones in header order.
func parseRanges(size int64, str string) (code int, ranges []byteRange) {
	eq := strings.IndexByte(str, '=')
	if eq == -1 {
		return 1, nil
	}
	n := len(str)
	index := eq + 1
	hasRange := false
	dash := -1
	isOWS := func(i int) bool { return i >= 0 && i < n && (str[i] == ' ' || str[i] == '\t') }
	for {
		endIndex := n
		if c := strings.IndexByte(str[index:], ','); c != -1 {
			endIndex = index + c
		}
		s, e := index, endIndex
		for isOWS(s) {
			s++
		}
		for isOWS(e - 1) {
			e--
		}
		index = endIndex + 1
		if s < e {
			hasRange = true
			code |= parseElement(str, s, e, &dash, size, &ranges)
		}
		if index >= n {
			break
		}
	}
	if !hasRange {
		return 1, ranges
	}
	return code, ranges
}

// parseElement parses the range element str[s:e], appending it to ranges when
// satisfiable, and returns the code bits it sets. dash caches the position of
// the next '-' across elements, as range-parser does.
func parseElement(str string, s, e int, dash *int, size int64, ranges *[]byteRange) int {
	if *dash < s {
		*dash = strings.IndexByte(str[s:], '-')
		if *dash == -1 {
			*dash = len(str)
		} else {
			*dash += s
		}
	}
	d := *dash
	if d >= e {
		return 1
	}
	var start, end int64
	if s == d {
		if e == d+1 { // just "-"
			return 1
		}
		suffix, ok := parsePos(str[d+1 : e])
		if !ok {
			return 1
		}
		if size == 0 && suffix > 0 {
			return 0 // a nonzero suffix of an empty file: skipped, not an error
		}
		start, end = max(size-suffix, 0), size-1
	} else {
		var ok bool
		if start, ok = parsePos(str[s:d]); !ok {
			// range-parser still checks start > end and clamps first, but
			// NaN fails both comparisons, so it ends up malformed either way.
			return 1
		}
		if e == d+1 {
			end = size - 1
		} else {
			if end, ok = parsePos(str[d+1 : e]); !ok {
				return 1
			}
			if start > end {
				return 1
			}
			end = min(end, size-1)
		}
	}
	if start > end {
		return 2
	}
	*ranges = append(*ranges, byteRange{start, end})
	return 0
}

// maxPos caps parsed positions. JS parses them as floats; any value this
// large compares the same way against real file sizes.
const maxPos = int64(1) << 62

// parsePos is range-parser's parsePos: only ASCII digits, and the empty
// string is 0.
func parsePos(s string) (int64, bool) {
	var v int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if v < maxPos {
			v = v*10 + int64(c-'0')
		}
	}
	return min(v, maxPos), true
}

// combineRanges is range-parser's combineRanges: overlapping and adjacent
// ranges merge, and the result is ordered by the first header position of
// each merged group.
func combineRanges(ranges []byteRange) []byteRange {
	type indexed struct {
		byteRange
		index int
	}
	ordered := make([]indexed, len(ranges))
	for i, r := range ranges {
		ordered[i] = indexed{r, i}
	}
	sort.SliceStable(ordered, func(a, b int) bool { return ordered[a].start < ordered[b].start })
	j := 0
	for i := 1; i < len(ordered); i++ {
		r, cur := ordered[i], &ordered[j]
		if r.start > cur.end+1 {
			j++
			ordered[j] = r
		} else {
			cur.end = max(cur.end, r.end)
			cur.index = min(cur.index, r.index)
		}
	}
	ordered = ordered[:j+1]
	sort.SliceStable(ordered, func(a, b int) bool { return ordered[a].index < ordered[b].index })
	out := make([]byteRange, len(ordered))
	for i, r := range ordered {
		out[i] = r.byteRange
	}
	return out
}
