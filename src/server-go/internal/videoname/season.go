package videoname

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

// Port of season/index.js and season/common.js, limited to what decides the
// seasons, episode numbers and full-season flag.

// Season is the season information parsed from a release or file name.
// EpisodeNumbers is float64 because JS returns fractional absolute episodes
// for specials (e.g. 12.5); season numbers are always whole.
type Season struct {
	Seasons        []int
	EpisodeNumbers []float64
	FullSeason     bool
}

var (
	sixDigitAirDateMatchExp = jsRegex(`(?<=[_.-])(?<airdate>(?<!\d)(?<airyear>[1-9]\d{1})(?<airmonth>[0-1][0-9])(?<airday>[0-3][0-9]))(?=[_.-])`)
	specialExp              = jsRegex(`Special`)
)

var episodeNumberWords = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}

// seasonResult holds the fields of the JS parse result that ParseSeason needs.
type seasonResult struct {
	seasonNumbers  []int
	episodeNumbers []float64
	fullSeason     bool
	releaseTokens  string
}

// ParseSeason mirrors JS parseSeason. It returns nil exactly when JS
// filenameParse(name, true) has no seasons key.
func ParseSeason(name string) *Season {
	for _, exp := range rejectedPatterns {
		if test(exp, name) {
			return nil
		}
	}
	substituted := name
	for _, sub := range preSubstitutions {
		substituted = replaceFirst(sub.exp, substituted, sub.replacement)
	}
	simpleTitle := normalizeSixDigitAirDate(substituted, replaceAll(seasonSimpleTitleExp, simplifyTitle(substituted), ""))
	for _, pattern := range seasonPatterns {
		m := exec(pattern.regex, simpleTitle)
		if m == nil {
			continue
		}
		result := parsePatternMatch(pattern.kind, m, simpleTitle)
		if result == nil {
			if pattern.kind == airDate {
				return nil
			}
			continue
		}
		return toSeason(result)
	}
	return nil
}

func parsePatternMatch(kind patternKind, m *regexp2.Match, simpleTitle string) *seasonResult {
	switch kind {
	case airDate:
		return parseAirDateGroups(m, simpleTitle)
	case seasonEpisode:
		return parseSeasonEpisodeGroups(m, simpleTitle)
	case seasonPack:
		return parseSeasonPackGroups(m, simpleTitle)
	case partialSeason:
		return parsePartialSeasonGroups(m, simpleTitle)
	default:
		return parseAbsoluteEpisodeGroups(m, simpleTitle)
	}
}

func toSeason(result *seasonResult) *Season {
	isSpecialFullSeason := result.fullSeason && test(specialExp, result.releaseTokens)
	seasons := result.seasonNumbers
	if seasons == nil {
		seasons = []int{}
	}
	episodes := result.episodeNumbers
	if episodes == nil {
		episodes = []float64{}
	}
	return &Season{
		Seasons:        seasons,
		EpisodeNumbers: episodes,
		FullSeason:     !isSpecialFullSeason && result.fullSeason,
	}
}

func normalizeSixDigitAirDate(title, simpleTitle string) string {
	m := exec(sixDigitAirDateMatchExp, title)
	if m == nil {
		return simpleTitle
	}
	airYear := groupValue(m, "airyear")
	airMonth := groupValue(m, "airmonth")
	airDay := groupValue(m, "airday")
	if airMonth == "00" && airDay == "00" {
		return simpleTitle
	}
	fixedDate := "20" + airYear + "." + airMonth + "." + airDay
	return strings.Replace(simpleTitle, groupValue(m, "airdate"), fixedDate, 1)
}

func parseAirDateGroups(m *regexp2.Match, simpleTitle string) *seasonResult {
	lastTokenIndex := indexOfEnd(simpleTitle, groupValue(m, "title"))
	airYearText := groupValue(m, "airyear")
	airMonthText := groupValue(m, "airmonth")
	airDayText := groupValue(m, "airday")
	if airYearText == "" || airMonthText == "" || airDayText == "" {
		return nil
	}
	airYear := parseIntJS(airYearText)
	airMonth := parseIntJS(airMonthText)
	airDay := parseIntJS(airDayText)
	if airMonth > 12 {
		airDay, airMonth = airMonth, airDay
	}
	if !isValidAirDate(airYear, airMonth, airDay) {
		return nil
	}
	lastTokenIndex = max(indexOfEnd(simpleTitle, airYearText), lastTokenIndex)
	lastTokenIndex = max(indexOfEnd(simpleTitle, airMonthText), lastTokenIndex)
	lastTokenIndex = max(indexOfEnd(simpleTitle, airDayText), lastTokenIndex)
	return finishResult(&seasonResult{}, simpleTitle, lastTokenIndex)
}

func parseSeasonEpisodeGroups(m *regexp2.Match, simpleTitle string) *seasonResult {
	// Repeated episode tokens capture the first season as `season` and the last as `season1`.
	// A multi-season episode list is unlikely, so let a later pattern try instead.
	if season1 := groupValue(m, "season1"); season1 != "" && jsNumber(season1) != jsNumber(groupValue(m, "season")) {
		return nil
	}
	result, lastTokenIndex := createBaseResult(m, simpleTitle)
	nextIndex := applySeasonNumbers(result, m, simpleTitle, lastTokenIndex)
	episodeIndex, ok := applyEpisodeNumbers(result, m, simpleTitle, nextIndex)
	if !ok {
		return nil
	}
	return finishResult(result, simpleTitle, episodeIndex)
}

func parseSeasonPackGroups(m *regexp2.Match, simpleTitle string) *seasonResult {
	// A descending season range like S03-S01 isn't a pack
	if season1 := groupValue(m, "season1"); season1 != "" && jsNumber(season1) < jsNumber(groupValue(m, "season")) {
		return nil
	}
	result, lastTokenIndex := createBaseResult(m, simpleTitle)
	nextIndex := applySeasonNumbers(result, m, simpleTitle, lastTokenIndex)
	result.fullSeason = true
	return finishResult(result, simpleTitle, nextIndex)
}

func parsePartialSeasonGroups(m *regexp2.Match, simpleTitle string) *seasonResult {
	result, lastTokenIndex := createBaseResult(m, simpleTitle)
	nextIndex := applySeasonNumbers(result, m, simpleTitle, lastTokenIndex)
	if groupValue(m, "seasonpart") == "" {
		result.fullSeason = true
	}
	return finishResult(result, simpleTitle, nextIndex)
}

func parseAbsoluteEpisodeGroups(m *regexp2.Match, simpleTitle string) *seasonResult {
	result, lastTokenIndex := createBaseResult(m, simpleTitle)
	nextIndex := applySeasonNumbers(result, m, simpleTitle, lastTokenIndex)
	nextIndex, ok := applyEpisodeNumbers(result, m, simpleTitle, nextIndex)
	if !ok {
		return nil
	}
	lastCapture, ok := applyAbsoluteEpisodeNumbers(result, m)
	if !ok {
		return nil
	}
	if lastCapture != "" {
		nextIndex = max(indexOfEnd(simpleTitle, lastCapture), nextIndex)
	}
	return finishResult(result, simpleTitle, nextIndex)
}

// createBaseResult only computes the index after the title; the series name
// is not returned by ParseSeason.
func createBaseResult(m *regexp2.Match, simpleTitle string) (*seasonResult, int) {
	return &seasonResult{}, indexOfEnd(simpleTitle, groupValue(m, "title"))
}

func applySeasonNumbers(result *seasonResult, m *regexp2.Match, simpleTitle string, lastTokenIndex int) int {
	nextIndex := lastTokenIndex
	seasons := []int{}
	for _, x := range presentGroups(m, "season", "season1") {
		nextIndex = max(indexOfEndAfter(simpleTitle, x, nextIndex), nextIndex)
		seasons = append(seasons, int(jsNumber(x)))
	}
	if len(seasons) > 1 {
		seasons = completeRange(seasons)
	}
	result.seasonNumbers = seasons
	return nextIndex
}

func applyEpisodeNumbers(result *seasonResult, m *regexp2.Match, simpleTitle string, lastTokenIndex int) (int, bool) {
	captures := presentGroups(m, "episode", "episode1")
	if len(captures) == 0 {
		return lastTokenIndex, true
	}
	first := parseEpisodeNumber(captures[0])
	last := parseEpisodeNumber(captures[len(captures)-1])
	episodes, ok := expandIntegerRange(first, last)
	if !ok {
		return 0, false
	}
	result.episodeNumbers = toFloats(episodes)
	nextIndex := lastTokenIndex
	for _, capture := range captures {
		nextIndex = max(indexOfEndAfter(simpleTitle, capture, nextIndex), nextIndex)
	}
	return nextIndex, true
}

// applyAbsoluteEpisodeNumbers returns the last absolute episode capture ("" when
// there is none) and false when JS returns null.
func applyAbsoluteEpisodeNumbers(result *seasonResult, m *regexp2.Match) (string, bool) {
	captures := presentGroups(m, "absoluteepisode", "absoluteepisode1")
	if len(captures) == 0 {
		return "", true
	}
	first := jsNumber(captures[0])
	lastCapture := captures[len(captures)-1]
	last := jsNumber(lastCapture)
	if math.IsNaN(first) || math.IsInf(first, 0) || math.IsNaN(last) || math.IsInf(last, 0) || first > last {
		return "", false
	}
	if first != math.Trunc(first) || last != math.Trunc(last) {
		if len(captures) != 1 {
			return "", false
		}
		// A fractional absolute episode (e.g. 12.5) is a special.
		result.episodeNumbers = []float64{first}
		return lastCapture, true
	}
	episodes, ok := expandIntegerRange(first, last)
	if !ok {
		return "", false
	}
	result.episodeNumbers = toFloats(episodes)
	return lastCapture, true
}

func finishResult(result *seasonResult, simpleTitle string, lastTokenIndex int) *seasonResult {
	// Like Sonarr, fall back to the whole title for release tokens.
	if lastTokenIndex != -1 && lastTokenIndex < len(simpleTitle) {
		result.releaseTokens = simpleTitle[lastTokenIndex:]
	} else {
		result.releaseTokens = simpleTitle
	}
	return result
}

// completeRange mirrors JS completeRange for a list of season numbers.
func completeRange(arr []int) []int {
	uniq := []int{}
	for _, v := range arr {
		if !slices.Contains(uniq, v) {
			uniq = append(uniq, v)
		}
	}
	if len(uniq) == 0 {
		return []int{}
	}
	r, ok := expandIntegerRange(float64(uniq[0]), float64(uniq[len(uniq)-1]))
	if !ok {
		return arr
	}
	return r
}

// presentGroups returns the values of the named groups that participated
// with a non-empty capture, in order.
func presentGroups(m *regexp2.Match, names ...string) []string {
	var values []string
	for _, name := range names {
		if v := groupValue(m, name); v != "" {
			values = append(values, v)
		}
	}
	return values
}

// parseEpisodeNumber: miniseries can spell out the part, e.g. "Part.One".
func parseEpisodeNumber(capture string) float64 {
	if i := slices.Index(episodeNumberWords, strings.ToLower(capture)); i != -1 {
		return float64(i)
	}
	return jsNumber(capture)
}

func expandIntegerRange(first, last float64) ([]int, bool) {
	if !isInteger(first) || !isInteger(last) || first > last {
		return nil, false
	}
	r := make([]int, 0, int(last-first)+1)
	for i := int(first); i <= int(last); i++ {
		r = append(r, i)
	}
	return r, true
}

func toFloats(ints []int) []float64 {
	r := make([]float64, len(ints))
	for i, v := range ints {
		r[i] = float64(v)
	}
	return r
}

func isInteger(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f)
}

// isValidAirDate mirrors JS isValidAirDate on new Date(year, month-1, day) in
// local time: the date must not overflow, not be in the future and not be
// before 1 February 1970.
func isValidAirDate(year, month, day int) bool {
	d := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.Local)
	if d.Year() != year || int(d.Month()) != month || d.Day() != day {
		return false
	}
	if d.After(time.Now()) {
		return false
	}
	return !d.Before(time.Date(1970, time.February, 1, 0, 0, 0, 0, time.Local))
}

func indexOfEnd(s, sub string) int {
	if sub == "" {
		return -1
	}
	i := strings.Index(s, sub)
	if i == -1 {
		return -1
	}
	return i + len(sub)
}

func indexOfEndAfter(s, sub string, start int) int {
	if sub == "" {
		return -1
	}
	start = max(0, start)
	if start > len(s) {
		return -1
	}
	i := strings.Index(s[start:], sub)
	if i == -1 {
		return -1
	}
	return start + i + len(sub)
}

var leadingIntExp = regexp.MustCompile(`^[+-]?\d+`)

// parseIntJS mirrors Number.parseInt(s, 10), returning math.MinInt for NaN.
func parseIntJS(s string) int {
	digits := leadingIntExp.FindString(jsTrim(s))
	if digits == "" {
		return math.MinInt
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return math.MinInt
	}
	return n
}

var jsDecimalExp = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$`)

// jsNumber mirrors JS Number(s) for decimal strings (the only kind the
// patterns capture), returning NaN for anything else.
func jsNumber(s string) float64 {
	s = jsTrim(s)
	if s == "" {
		return 0
	}
	if !jsDecimalExp.MatchString(s) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return f
}
