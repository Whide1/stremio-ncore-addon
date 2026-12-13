package videoname

import "strings"

// Port of the parts of title/cleanup.js, website.js, source.js and
// videoCodec.js that parseSeason reaches: simplifyTitle and its patterns.
// releaseTitleCleaner and removeFileExtension are only used for the season
// remainder, which ParseSeason does not return, so they are not ported.

var (
	resolutionOrCodecDetailsExp = jsRegex(`\s*(?:480[ip]|576[ip]|720[ip]|1080[ip]|2160[ip]|HVEC|[xh][\W_]?26[45]|DD\W?5\W1|[<>?*:|]|848x480|1280x720|1920x1080)((8|10)b(it))?`)
	websitePrefixExp            = jsRegex(`^(?:(?:\[|\()[ \t]{0,32})?(?:www\.)?[-a-z0-9-]{1,256}\.(?<!Naruto-Kun\.)(?:[a-z]{2,6}\.[a-z]{2,6}|xn--[a-z0-9-]{4,59}|[a-z]{2,63})\b(?:[ \t]{0,32}(?:\]|\))|[ -]{2,})[ -]{0,64}`)
	websitePostfixExp           = jsRegex(`(?:\[[ \t]{0,32}(?:www\.)?[-a-z0-9-]{1,256}\.(?<!Naruto-Kun\.)(?:[a-z]{2,6}\.[a-z]{2,6}|xn--[a-z0-9-]{4,59}|[a-z]{2,63})\b[ \t]{0,32}\]|[ -]{2,}(?:www\.)?[-a-z0-9-]{1,256}\.(?<!Naruto-Kun\.)(?:[a-z]{2,6}\.[a-z]{2,6}|xn--[a-z0-9-]{4,59}|[a-z]{2,63})\b)$`)
	cleanTorrentPrefixRegex     = jsRegex(`^\[(?:REQ)\]`)
	cleanTorrentSuffixExp       = jsRegex(`\[(?:ettv|rartv|rarbg|cttv|publichd)\]$`)
	// commonSourceMarkersGlobalExp is commonSourceMarkerExp with the g flag.
	commonSourceMarkersGlobalExp = jsRegex(`\b(Bluray|(dvdr?|BD)rip|HDTV|HDRip|TS|R5|CAM|SCR|(WEB|DVD)?.?SCREENER|DiVX|xvid|web-?dl)\b`)
	webdlExp                     = jsRegex(`\b(WEB[-_. ]DL(?:mux)?|HDRIP|WEBDL|NF|DP|APTV|NETFLIX|NetflixU?HD|DSNY|DSNP|DisneyHD|HMAX|HBOMaxHD|AMZN|AmazonHD|AmazonSD|iTunesHD|MaxdomeHD|WebHD\b|[. ]WEB[. ](?:[xh][ .]?26[456]|AVC|HEVC|EAC3|DDP?[ .]?5[. ]1)|(?:480|576|720|\d{3,4}0)p[-. ](?:Hybrid[-_. ]?)?WEB[-. ]|[-. ]WEB[-. ](?:480|576|720|\d{3,4}0)p|\b\s\/\sWEB\s\/\s\b|(?:AMZN|ATVP|NF|DP)[. -]WEB[. -](?!Rip))\b`)
	// codecGlobalExp is videoCodec.js codecExp with the g flag.
	codecGlobalExp = jsRegex(`h[-_. ]?264|h[-_. ]?265|x265|HEVC|x264|XvidHD|X-?vid|divx|WMV|DVDR\b|\bAV1\b|\bVP9\b|\bAVC\b`)
)

// simplifyTitle mirrors JS simplifyTitle: the cleanup passes in order, each
// removing the first match (or every match for the global patterns).
func simplifyTitle(title string) string {
	title = replaceFirst(resolutionOrCodecDetailsExp, title, "")
	title = replaceFirst(websitePrefixExp, title, "")
	title = replaceFirst(websitePostfixExp, title, "")
	title = replaceFirst(cleanTorrentPrefixRegex, title, "")
	title = replaceFirst(cleanTorrentSuffixExp, title, "")
	title = replaceAll(commonSourceMarkersGlobalExp, title, "")
	title = replaceFirst(webdlExp, title, "")
	title = replaceAll(codecGlobalExp, title, "")
	return jsTrim(title)
}

// jsTrim mirrors String.prototype.trim (JS whitespace and line terminators).
func jsTrim(s string) string {
	return strings.TrimFunc(s, isJSWhitespace)
}

func isJSWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}
