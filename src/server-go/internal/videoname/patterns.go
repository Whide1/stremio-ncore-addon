package videoname

import "github.com/dlclark/regexp2"

// Port of season/patterns.js. Every pattern is a JS /i regex unless noted;
// the order matters, the first pattern that matches and parses wins.

type patternKind int

const (
	airDate patternKind = iota // stopOnNull: a failed parse ends parsing
	seasonEpisode
	seasonPack
	partialSeason
	absoluteEpisode
)

type seasonPattern struct {
	name  string
	kind  patternKind
	regex *regexp2.Regexp
}

// Sonarr's .NET patterns repeat named groups like `(?:E(?<episode>\d+))+` and
// read every capture. The JS library keeps only the last repetition, so
// repeated tokens are written as the first token followed by a repeated tail:
// `episode`/`season`/`absoluteepisode` hold the first capture and
// `episode1`/`season1`/`absoluteepisode1` hold the last.
var seasonPatterns = []seasonPattern{
	{"daily-airdate-no-title", airDate, jsRegex(`^(?<airyear>19[6-9]\d|20\d\d)(?<sep>[-_]?)(?<airmonth>0\d|1[0-2])\k<sep>(?<airday>[0-2]\d|3[01])(?!\d)`)},
	{"multi-part-no-title", seasonEpisode, jsRegex(`^\W*S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))[ex]{1,2}(?<episode>\d{1,3}(?!\d+))(?:[ex]{1,2}\d{1,3}(?!\d+))*(?:\W*S?(?<season1>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))(?:[ex]{1,2}(?<episode1>\d{1,3}(?!\d+)))+)+`)},
	{"multi-episode-with-title", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ([]+S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))[-_. ]?[ex](?!26[45])(?<episode>\d{1,3}(?!\d+))(?:(?:[-_. ]?[ex]|[-_](?=\d{1,3}(?![\da-z])))(?!26[45])(?<episode1>\d{1,3}(?!\d+)))+`)},
	{"multi-episode-with-title-and-trailing-info", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)(?:\d{1,2})(?!\d+))(?:[ex]|\W[ex]|_){1,2}(?<episode>\d{2,3}(?!\d+))(?:(?:[-_]?\W?[ex]|[-_]{1,2}(?=\d{2,3}(?![\da-z])))(?<episode1>\d{2,3}(?!\d+)))+)[^[\]\r\n]*(?:\[[^\]\r\n]+\])(?!\\)`)},
	{"multi-episode-no-title", seasonEpisode, jsRegex(`^S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))(?:[-_]|[ex]){1,2}(?<episode>\d{2,3}(?!\d+))(?:(?:[-_]|[ex]){1,2}(?<episode1>\d{2,3}(?!\d+)))+`)},
	{"single-episode-no-title", seasonEpisode, jsRegex(`^(?:S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))(?:(?:[-_ ]?[ex])(?<episode>\d{2,3}(?!\d+))))`)},
	{"anime-subgroup-title-episode-absolute", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)(?<title>[^\r\n]+?)[-_. ](?:Episode)[-_. ]+(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+)))*[-_. ]*(?<hash>\[\w{8}\])?(?:$|\.)?`)},
	{"anime-subgroup-absolute-plus-season-episode", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\](?:_|-|\s|\.)?)(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+(?<absoluteepisode>\d{2,3}(\.\d{1,2})?)(?:(?:[-_\W](?<![()[!]))+(?<absoluteepisode1>\d{2,3}(\.\d{1,2})?))*(?:_|-|\s|\.)+(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]|\W[ex]){1,2}(?<episode>\d{2}(?!\d+))(?:(?:-|[ex]|\W[ex]){1,2}(?<episode1>\d{2}(?!\d+)))*)[^\r\n]*(?:$|\.)`)},
	{"anime-subgroup-season-episode-plus-absolute", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\](?:_|-|\s|\.)?)(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]|\W[ex]){1,2}(?<episode>\d{2}(?!\d+))(?:(?:-|[ex]|\W[ex]){1,2}(?<episode1>\d{2}(?!\d+)))*)(?:_|-|\s|\.)+(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+))(?:(?:_|-|\s|\.)+(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+)))*[^\r\n]*(?:$|\.)`)},
	{"anime-subgroup-season-episode", seasonEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\](?:_|-|\s|\.)?)(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:[ex]|\W[ex]){1,2}(?<episode>\d{2}(?!\d+))(?:(?:[ex]|\W[ex]){1,2}(?<episode1>\d{2}(?!\d+)))*)(?:\s|\.)[^\r\n]*(?:$|\.)`)},
	{"anime-subgroup-title-tilde-batch", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)(?<![-_. ]|\b0\d+) - [-_. ]?(?<absoluteepisode>\d{2,4}(\.\d{1,2})?(?!\d+))\s?~\s?(?<absoluteepisode1>\d{2,4}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<special>special|ova|ovd))?[^\r\n]*(?:$|\.mkv)`)},
	{"anime-subgroup-title-with-trailing-number", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^-\r\n]*?\d+)[-_. ]+[-_. ]?(?<absoluteepisode>\d{3}(\.\d{1,2})?(?!\d+))(?:[-_. ]?(?<absoluteepisode1>\d{3}(\.\d{1,2})?(?!\d+)))*(?:[-_. ]+(?<special>special|ova|ovd))?[^\r\n]*(?:$|\.mkv)`)},
	{"anime-subgroup-title-dash-absolute", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[. ]-[. ](?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+|[-]))(?:[. ]-[. ](?<absoluteepisode1>\d{2,3}(\.\d{1,2})?(?!\d+|[-])))*(?:[-_. ]+(?<special>special|ova|ovd))?[^\r\n]*(?:$|\.mkv)`)},
	{"anime-subgroup-multi-season-pack", seasonPack, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[-_. ]+S(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:(?:-S?|[-_. ]{1,3}S)(?<season1>(?<!\d+)\d{1,2}(?!\d+)))+`)},
	{"anime-subgroup-partial-season-pack", partialSeason, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)\W+S(?<season>(?<!\d+)\d{1,2}(?!\d+))\W+(?:(?:(?:Part|Vol)\W?|(?<!\d+\W+)e|p)(?<seasonpart>\d{1,2}(?!\d+)))+`)},
	{"anime-subgroup-title-dash-absolute-range", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^-\r\n]+?)(?<![-_. ]|\b0\d+) - [-_. ]?(?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]?(?<absoluteepisode1>\d{2,3}(\.\d{1,2})?(?!\d+)))*(?:[-_. ]+(?<special>special|ova|ovd))?[^\r\n]*(?:$|\.mkv)`)},
	{"anime-subgroup-title-season-pack", seasonPack, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[-_. ]+S(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?![ex]?\d+))[^\r\n]+?(?:$|\.mkv)`)},
	{"season-only-bracketed", seasonPack, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ])?(?<title>[^\r\n]+?)[-_. ]+?[[(](?:S|Season|Saison|Series|Stagione|Sezon)[-_. ]?(?<season>\d{1,2}(?![-_. ]?\d+))(?:[-_. )\]]|$)+(?<extras>EXTRAS|SUBPACK)?(?!\\)`)},
	{"anime-subgroup-title-absolute", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[-_. ]+\(?[-_. ]?#?(?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]?#?(?<absoluteepisode1>\d{2,3}(\.\d{1,2})?(?!\d+)))*\)?(?:[-_. ]+(?<special>special|ova|ovd))?[^\r\n]*(?:$|\.mkv)`)},
	{"multi-episode-repeated", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))(?:[ex]|[-_. ]e){1,2}(?<episode>\d{1,3}(?!\d+))(?:(?:[ex]|[-_. ]e){1,2}\d{1,3}(?!\d+))*(?:(?:[-_\W](?<![()[!]))+S?(?<season1>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))(?:(?:[ex]|[-_. ]e){1,2}(?<episode1>\d{1,3}(?!\d+)))+)+`)},
	{"single-episode-with-title", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)(?:\d{1,2})(?!\d+))(?!_{1,2}\d)(?:[ex]|\W[ex]|_){1,2}(?<episode>(?!265|264)\d{2,3}(?!\d+|(?:[ex]|\W[ex]|_|-){1,3}\d)))`)},
	{"single-episode-underscore-with-title", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)(?:\d{1,2})(?!\d+))_{1,2}(?<episode>(?!265|264)\d{2,3}(?!\d+|(?:[ex]|\W[ex]|_|-){1,2})))`)},
	{"anime-title-season-episode-plus-absolute-subgroup", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:(?:[ex]|\W[ex]){1,2}(?<episode>(?<!\d+)\d{2}(?!\d+))))[-_. ]+(?<absoluteepisode>(?<!\d+)\d{3}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<absoluteepisode1>(?<!\d+)\d{3}(\.\d{1,2})?(?!\d+)))*[^[\]\r\n]*\[(?<subgroup>[^\]\r\n]+)\](?:$|\.mkv)`)},
	{"anime-title-episode-absolute-subgroup", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]Episode[-_. ]+(?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<absoluteepisode1>\d{2,3}(\.\d{1,2})?(?!\d+)))*[^[\]\r\n]*\[(?<subgroup>[^\]\r\n]+)\][^\r\n]*(?:$|\.)`)},
	{"anime-title-absolute-subgroup-hash", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:_|-|\s|\.)+(?<absoluteepisode>\d{3}(\.\d{1,2})(?!\d+))(?:(?:_|-|\s|\.)+(?<absoluteepisode1>\d{3}(\.\d{1,2})(?!\d+)))*[^[\]\r\n]*\[(?<subgroup>[^\]\r\n]+)\][^\r\n]*(?:$|\.)`)},
	{"anime-absolute-ep-range", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)(?:_|\s|\.)+(?:e|ep)(?<absoluteepisode>\d{2,3}(\.\d{1,2})?)-(?<absoluteepisode1>(?<!\d+)\d{1,2}(\.\d{1,2})?(?!\d+|-))[^\r\n]*(?:$|\.)`)},
	{"anime-absolute-number-range", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)[_. ]+(?<absoluteepisode>(?<!\d+)\d{1,2}(\.\d{1,2})?(?!\d+))-(?<absoluteepisode1>(?<!\d+)\d{1,2}(\.\d{1,2})?(?!\d+|-))[-_. ]*(?<hash>\[\w{8}\])?(?:$|\.)?`)},
	{"anime-title-absolute-hash", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:_|-|\s|\.)+(?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+))(?:(?:_|-|\s|\.)+(?<absoluteepisode1>\d{2,3}(\.\d{1,2})?(?!\d+)))*(?:[-_. ]+(?<special>special|ova|ovd))?[-_. ]+[^[\]\r\n]*(?<hash>\[\w{8}\])(?:$|\.)`)},
	{"airdate-plus-season-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)?\W*(?<airdate>\d{4}\W+[0-1][0-9]\W+[0-3][0-9])(?!\W+[0-3][0-9])[-_. ](?:s?(?<season>(?<!\d+)(?:\d{1,2})(?!\d+)))(?:[ex](?<episode>(?<!\d+)(?:\d{1,3})(?!\d+)))`)},
	{"airdate-and-season-episode", airDate, jsRegex(`^(?<title>[^\r\n]+?)?\W*(?<airyear>\d{4})\W+(?<airmonth>[0-1][0-9])\W+(?<airday>[0-3][0-9])(?!\W+[0-3][0-9])[^\r\n]*?(?:s?(?<season>(?<!\d+)(?:\d{1,2})(?!\d+)))(?:[ex](?<episode>(?<!\d+)(?:\d{1,3})(?!\d+)))`)},
	{"absolute-episode-and-airdate", airDate, jsRegex(`^(?<title>[^\r\n]+?)?[-_. ]e\d{2,3}(?!\d)[-_. ](?<airyear>\d{4})\W+(?<airmonth>[0-1][0-9])\W+(?<airday>[0-3][0-9])(?!\W+[0-3][0-9])[^\r\n]+?\[[a-z]+\]`)},
	{"four-digit-season-s-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+S(?<season>(?<!\d+)(?:\d{4})(?!\d+))(?:e|\We|_){1,2}(?<episode>\d{2,3}(?!\d+))(?:(?:-|e|\We|_){1,2}(?<episode1>\d{2,3}(?!\d+)))*)\W?(?!\\)`)},
	{"four-digit-season-x-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+(?<season>(?<!\d+)(?:\d{4})(?!\d+))(?:x|\Wx){1,2}(?<episode>\d{2,3}(?!\d+))(?:(?:-|x|\Wx|_){1,2}(?<episode1>\d{2,3}(?!\d+)))*)\W?(?!\\)`)},
	{"season-dot-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+S(?<season>(?<!\d+)\d{2}(?!\d+))\.(?<episode>\d{2,3}(?!\d+))(?:[-_. ]|$)`)},
	{"multi-season-pack", seasonPack, jsRegex(`^(?<title>[^\r\n]+?)(?:Complete Series)?[-_. ]+(?:S|(?:Season|Saison|Series|Stagione)[_. ])(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:(?:[-_. ]|[-_. ]?-[-_. ]?)(?:S|(?:Season|Saison|Series|Stagione)[_. ])?(?<season1>(?<!\d+)\d{1,2}(?!\d+|\.\d|[a-z])))+`)},
	{"season-disc-pack", partialSeason, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]+S(?<season>(?<!\d+)\d{1,2}(?!\d+))D(?<seasonpart>\d{1,3}(?!\d+))(?:[-_. ]|$)`)},
	{"partial-season-pack", partialSeason, jsRegex(`^(?<title>[^\r\n]+?)(?:\W+S(?<season>(?<!\d+)(?:\d{1,2})(?!\d+))\W+(?:(?:(?:Part|Vol)\W?|(?<!\d+\W+)e|p)(?<seasonpart>\d{1,2}(?!\d+)))+)`)},
	{"anime-subgroup-four-digit-absolute-range", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[-_. ]+?\(?(?!(?:19|20)\d{2}(?!\d))(?<absoluteepisode>\d{4}(\.\d{1,2})?(?!\d+))-(?<absoluteepisode1>\d{4}(\.\d{1,2})?(?!\d+))\)?`)},
	{"anime-subgroup-four-digit-absolute", absoluteEpisode, jsRegex(`^\[(?<subgroup>[^\]\r\n]+)\][-_. ]?(?<title>[^\r\n]+?)[-_. ]+?(?!(?:19|20)\d{2}(?!\d))(?<absoluteepisode>\d{4}(\.\d{1,2})?(?!\d+))`)},
	{"miniseries-multi-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-._ ][e])(?<episode>\d{2,3}(?!\d+))(?:(?:-?[e])(?<episode1>\d{2,3}(?!\d+)))+`)},
	{"five-digit-episode-with-title", seasonEpisode, jsRegex(`^(?:(?<title>[^\r\n]+?)(?:_|-|\s|\.)+)(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+)))(?:(?:-|[ex]|\W[ex]|_){1,2}(?<episode>(?<!\d+)\d{5}(?!\d+)))`)},
	{"five-digit-multi-episode-with-title", seasonEpisode, jsRegex(`^(?:(?<title>[^\r\n]+?)(?:_|-|\s|\.)+)(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+)))(?:[-_. ]{1,3}ep){1,2}(?<episode>(?<!\d+)\d{5}(?!\d+))(?:(?:[-_. ]{1,3}ep){1,2}(?<episode1>(?<!\d+)\d{5}(?!\d+)))*`)},
	{"ymd-airdate", airDate, jsRegex(`^(?<title>[^\r\n]+?)?\W*(?<airyear>\d{4})[-_. ]+(?<airmonth>[0-1][0-9])[-_. ]+(?<airday>[0-3][0-9])(?![-_. ]+[0-3][0-9])`)},
	{"anime-title-four-digit-absolute-subgroup", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]+(?!(?:19|20)\d{2}(?!\d))(?<absoluteepisode>(?<!\d+)\d{4}(?!\d+))[-_. ]\[(?<subgroup>[^\]\r\n]+)\]`)},
	{"anime-title-dash-four-digit-absolute", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?) - (?!(?:19|20)\d{2}(?!\d))(?<absoluteepisode>(?<!\d)[1-9]\d{3})(?:\s?[-~]\s?(?<absoluteepisode1>[1-9]\d{3}))?(?!\d)(?:v\d)?(?=\s*(?:[[(]|$))`)},
	{"miniseries-year-title-part-number", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?\d{4})\W+(?:Part\W?|e)(?<episode>\d{1,2}(?!\d+))(?:(?:Part\W?|e)(?<episode1>\d{1,2}(?!\d+)))*`)},
	{"three-digit-season-multi-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]+S(?<season>(?<!\d+)\d{3}(?!\d+))E(?<episode>(?<!\d+)\d{2}(?!\d+))(?:-[ex](?<episode1>(?<!\d+)\d{2}(?!\d+)))?(?:[_. ]|$)(?!\\)`)},
	{"miniseries-x-of-y", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:\W+(?:(?<episode>(?<!\d+)\d{1,2}(?!\d+))of\d+)+)`)},
	{"season-episode-words", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)(?:[-_\W](?<![()[]))+(?:\W?Season\W?)(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:\W|_)+(?:Episode\W)[-_. ]?(?<episode>(?<!\d+)\d{1,2}(?!\d+))(?:[-_. ]?(?<episode1>(?<!\d+)\d{1,2}(?!\d+)))*`)},
	{"multi-episode-square-brackets", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)[-._ ]+\[S(?<season>(?<!\d+)\d{2}(?!\d+))[E-]{1,2}(?<episode>(?<!\d+)\d{2}(?!\d+))(?:[E-]{1,2}(?<episode1>(?<!\d+)\d{2}(?!\d+)))*\]`)},
	{"multi-episode-no-space-before-season", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)S(?<season>(?<!\d+)\d{2}(?!\d+))E(?<episode>(?<!\d+)\d{2}(?!\d+))(?:E(?<episode1>(?<!\d+)\d{2}(?!\d+)))*`)},
	{"single-episode-ep-label", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)(?:\W?|_)S(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:\W|_)?Ep?[ ._]?(?<episode>(?<!\d+)\d{1,2}(?!\d+))`)},
	{"three-digit-season", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)(?:\W?|_)S(?<season>(?<!\d+)\d{3}(?!\d+))(?:\W|_)?E(?<episode>(?<!\d+)\d{1,2}(?!\d+))`)},
	{"separated-season-and-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:_|-|\s|\.)+S(?<season>\d{2}(?!\d+))(\W-\W)E(?<episode>(?<!\d+)\d{2}(?!\d+))(?!\\)`)},
	{"season-episode-square-brackets", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+\[S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]|\W[ex]|_){1,2}(?<episode>(?<!\d+)\d{2}(?!\d+|i|p))(?:(?:-|[ex]|\W[ex]|_){1,2}(?<episode1>(?<!\d+)\d{2}(?!\d+|i|p)))*\])\W?(?!\\)`)},
	{"anime-title-with-season-number-absolute", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?S\d{1,2})[-_. ]{3,}(?:EP)?(?<absoluteepisode>\d{2,3}(\.\d{1,2})?(?!\d+|[-]))`)},
	{"anime-french-title-single-episode", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)[-_. ]+(?:Episode[-_. ]+)(?<absoluteepisode>\d{1}(\.\d{1,2})?(?!\d+))`)},
	{"season-only-followed-by-year", seasonPack, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]+?(?:S|Season|Saison|Series|Stagione)[-_. ]?(?<season>\d{1,2}(?=[-_. ]\d{4}[-_. ]+))(?<extras>EXTRAS|SUBPACK)?(?!\\)`)},
	{"season-only", seasonPack, jsRegex(`^(?<title>[^\r\n]+?)[-_. /]+?(?:S|Season|Saison|Series|Stagione)[-_. ]?(?<season>\d{1,2}(?![-_. ]?\d+))(?:[-_. /]|$)+(?<extras>EXTRAS|SUBPACK)?(?!\\)`)},
	{"four-digit-season-only", seasonPack, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]+?(?:S|Season|Saison|Series|Stagione)[-_. ]?(?<season>\d{4}(?![-_. ]?\d+))(\W+|_|$)(?<extras>EXTRAS|SUBPACK)?(?!\\)`)},
	{"spanish-temporada-cap", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-_. ]+?Temporada[^\r\n]+?|\[[^\]\r\n]*\])\[Cap[-_. ]+(?<season>(?<!\d+)\d{1,2})(?<episode>(?<!e|x)(?:[1-9][0-9]|[0][1-9]))(?:[-_. ]+(?<season1>(?<!\d+)\d{1,2})(?<episode1>(?<!e|x)(?:[1-9][0-9]|[0][1-9])))*\]`)},
	{"three-digit-episode-numbering", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)?(?:[_.](?<![()[!]))+(?<season>(?<!\d+)[1-9])(?<episode>[1-9][0-9]|[0][1-9])(?![a-z]|\d+)(?:(?:[_.](?<![()[!]))+(?<season1>(?<!\d+)[1-9])(?<episode1>[1-9][0-9]|[0][1-9])(?![a-z]|\d+))*(?:[_.]|$)`)},
	{"four-digit-episode-number-no-title", seasonEpisode, jsRegex(`^(?:S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]|\W[ex]|_){1,2}(?<episode>\d{4}(?!\d+|i|p))(?:(?:-|[ex]|\W[ex]|_){1,2}(?<episode1>\d{4}(?!\d+|i|p)))*)(\W+|_|$)(?!\\)`)},
	{"four-digit-episode-number-with-title", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]|\W[ex]|_){1,2}(?<episode>\d{4}(?!\d+|i|p))(?:(?:-|[ex]|\W[ex]|_){1,2}(?<episode1>\d{4}(?!\d+|i|p)))*)\W?(?!\\)`)},
	{"turkish-bolum", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)[_. ](?<absoluteepisode>\d{1,4})[_. ]+(?:BLM|B[oö]l[uü]m)`)},
	{"mdy-airdate", airDate, jsRegex(`^(?<title>[^\r\n]+?)?\W*(?<airmonth>[0-1][0-9])[-_. ]+(?<airday>[0-3][0-9])[-_. ]+(?<airyear>\d{4})(?!\d+)`)},
	{"anime-title-e-absolute", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)(?:_|-|\s|\.)+(?:e|ep)(?<absoluteepisode>(?:\d{3}|\d{4})(\.\d{1,2})?)(?:(?:_|-|\s|\.)+(?:e|ep)(?<absoluteepisode1>(?:\d{3}|\d{4})(\.\d{1,2})?))*[-_. ]`)},
	{"four-digit-scene-numbering", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)?(?:(?:[-_. ](?<![()[!]))*(?<!\d{1,2}-)(?<season>(?<!\d+|\(|\[|e|x)\d{2})(?<episode>(?<!e|x)(?:[1-9][0-9]|[0][1-9])(?!p|i|\d+|\)|\]|\W\d+|\W(?:e|ep|x)\d+)))+([-_. ]+|$)(?!\\)`)},
	{"dutch-season-afl", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ]Se\.(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))[-_ ]?afl\.(?<episode>\d{1,3}(?!\d+))(?:(?:-|[-_ ]en[-_ ])(?<episode1>\d{1,3}(?!\d+)))*`)},
	{"single-digit-episode", seasonEpisode, jsRegex(`^(?<title>[^\r\n]*?)(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)\d{1,2}(?!\d+))(?:-|[ex]){1,2}(?<episode>\d{1})(?:(?:(?:[-_\W](?<![()[!]))+S?(?<season1>(?<!\d+)\d{1,2}(?!\d+)))?(?:-|[ex]){1,2}(?<episode1>\d{1}))*(\W+|_|$)(?!\\)`)},
	{"itunes-season-folder", seasonEpisode, jsRegex(`^(?:Season(?:_|-|\s|\.)(?<season>(?<!\d+)\d{1,2}(?!\d+)))(?:_|-|\s|\.)(?<episode>(?<!\d+)\d{1,2}(?!\d+))`)},
	{"itunes-season-episode", seasonEpisode, jsRegex(`^(?:(?<season>(?<!\d+)(?:\d{1,2})(?!\d+))(?:-(?<episode>\d{2,3}(?!\d+))))`)},
	{"miniseries-part-number", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)\W+(?:Part\W?|(?<!\d+\W+)e)(?<episode>\d{1,2}(?!\d+))(?:(?:Part\W?|(?<!\d+\W+)e)(?<episode1>\d{1,2}(?!\d+)))*`)},
	{"miniseries-part-word", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:\W+(?:Part[-._ ](?<episode>One|Two|Three|Four|Five|Six|Seven|Eight|Nine)(?:[-._ ]|$)))`)},
	{"anime-absolute-ep-label", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)(?:_|-|\s|\.)+(?:e|ep)(?<absoluteepisode>\d{2,4}(\.\d{1,2})?)(?:(?:_|-|\s|\.)+(?:e|ep)(?<absoluteepisode1>\d{2,4}(\.\d{1,2})?))*[^\r\n]*(?:$|\.)`)},
	{"anime-title-episode-absolute", absoluteEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ](?:Episode)[-_. ]+(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+)))*[-_. ]*(?<hash>\[\w{8}\])?(?:$|\.)?`)},
	{"spanish-temporada-season-only", seasonPack, jsRegex(`^(?<title>[^\r\n]+?)[_. ]-[_. ]Temporada[-_. ]?(?<season>\d{1,2}(?![_. ]?\d+))(?:[_. ]|$)+(?<extras>EXTRAS|SUBPACK)?(?!\\)`)},
	{"anime-title-absolute-number", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)[-_. ]+(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+))(?:[-_. ]+(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+)))*[-_. ]*(?<hash>\[\w{8}\])?(?:$|\.)?`)},
	{"anime-title-braced-absolute-number", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+))(?:(?:[-_\W](?<![()[!]))+(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+)))*[-_. ]*(?<hash>\[\w{8}\])?(?:$|\.)?`)},
	{"anime-title-bracketed-absolute", absoluteEpisode, jsRegex(`^(?:\[(?<subgroup>[^\]\r\n]+)\][-_. ]?)?(?<title>[^\r\n]+?)[-_. ]\[-?(?<absoluteepisode>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+|[ip]))(?:-?(?<absoluteepisode1>(?<!\d+)\d{2,3}(\.\d{1,2})?(?!\d+|[ip])))*\][-_. ]`)},
	{"extant-multi-episode-numbering", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)[-_. ](?<season>0?\d)(?<episode>\d{2})(?<episode1>\d{2})(?!\d+)[-_. ]`)},
	{"single-digit-episode-no-title", seasonEpisode, jsRegex(`^S?(?<season>(?<!\d+)(?:\d{1,2}|\d{4})(?!\d+))[-_ ]?[ex](?<episode>\d(?!\d+))`)},
	{"three-digit-season-with-title", seasonEpisode, jsRegex(`^(?<title>[^\r\n]+?)(?:[-_\W](?<![()[!]))+S?(?<season>(?<!\d+)\d{3}(?!\d+))(?:[ex]|\W[ex]){1,2}(?<episode>\d{2,3}(?!\d+))(?:(?:-|[ex]|\W[ex]|_){1,2}(?<episode1>\d{2,3}(?!\d+)))*(?:[-_. ]|$)`)},
}

// loopReset names a capture group that is optional inside a quantified group,
// and an anchor group that captures exactly once in every iteration of that
// same loop. JS resets captures at the start of each loop iteration, so such
// a group only counts when it was captured in the last iteration; regexp2
// (.NET semantics) keeps the capture from an earlier iteration.
type loopReset struct {
	group  string
	anchor string
}

// loopResets lists, per pattern name, the groups that need JS's per-iteration
// reset. Every other named group inside a loop in seasonPatterns is required
// in each iteration, so its last capture is the same in JS and regexp2.
var loopResets = map[string][]loopReset{
	// (?:(?:...S?(?<season1>...))?(?:-|[ex]){1,2}(?<episode1>\d{1}))*
	"single-digit-episode": {{group: "season1", anchor: "episode1"}},
}

// seasonSimpleTitleExp removes resolutions and bit depths that simplifyTitle
// leaves behind (used with replaceAll).
var seasonSimpleTitleExp = jsRegex(`(?:(?:480|540|576|720|1080|1440|2160)[ip]|(?<![a-z\d])[248]k(?![a-z\d])|(?<![a-f\d])(?:8|10)[ -]?(?:b(?![a-z\d])|bits?))\s*?`)

// preSubstitutions are applied (first match only) before the season patterns.
var preSubstitutions = []struct {
	exp         *regexp2.Regexp
	replacement string
}{
	// Korean series without a season number, replace with S01Exxx and remove the air date
	{jsRegexCaseSensitive(`\.E(\d{2,4})\.\d{6}\.(.*-(?:F1RST|NEXT)(?:\.[a-z\d]{2,4})?)$`), ".S01E$1.$2"},
}

var rejectedPatterns = []*regexp2.Regexp{
	jsRegex(`^[0-9a-zA-Z]{32}`),
	jsRegex(`^[a-z0-9]{24}$`),
	// NZBGeek hashes, case sensitive since they are close to 101 style episode numbering
	jsRegexCaseSensitive(`^[A-Z]{11}\d{3}$`),
	jsRegexCaseSensitive(`^[a-z]{12}\d{3}$`),
	jsRegex(`^Backup_\d{5,}S\d{2}-\d{2}$`),
	jsRegexCaseSensitive(`^123$`),
	jsRegex(`^abc$`),
	jsRegex(`^abc[-_. ]xyz`),
	jsRegex(`^b00bs$`),
	jsRegexCaseSensitive(`^\d{6}_\d{2}$`),
}
