package stream

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

var languageEmoji = map[user.Language]string{
	user.LanguageHU: "🇭🇺",
	user.LanguageEN: "🇬🇧",
}

var byteUnits = []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}

// FormatBytes ports the TS formatBytes: parseFloat(x.toFixed(2)) plus unit.
func FormatBytes(n int64) string {
	if n == 0 {
		return "0 Bytes"
	}
	idx := int(math.Floor(math.Log(float64(n)) / math.Log(1024)))
	idx = max(0, min(idx, len(byteUnits)-1))
	x := float64(n) / math.Pow(1024, float64(idx))
	return toFixed2(x) + " " + byteUnits[idx]
}

// toFixed2 is parseFloat(x.toFixed(2)).toString() for x >= 0: the nearest
// hundredth of x's exact value, ties rounding up, trailing zeros dropped.
func toFixed2(x float64) string {
	v := new(big.Float).SetPrec(256).SetFloat64(x)
	v.Mul(v, big.NewFloat(100))
	v.Add(v, big.NewFloat(0.5))
	i, _ := v.Int(nil) // truncation == floor for x >= 0
	s := i.String()
	for len(s) < 3 {
		s = "0" + s
	}
	whole, frac := s[:len(s)-2], strings.TrimRight(s[len(s)-2:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// DescriptionInput is everything the stream description is built from.
type DescriptionInput struct {
	DisplayLanguage, TorrentLanguage user.Language
	IsRecommended, IsSpeculated      bool
	FileName                         string
	FileSize                         int64
	Resolution                       string
	Seeders                          int
	// TorboxStatus is "", "cached" or "uncached".
	TorboxStatus string
}

// Description builds the multi-line stream description.
func Description(in DescriptionInput) string {
	hu := in.DisplayLanguage == user.LanguageHU
	var b strings.Builder
	switch in.TorboxStatus {
	case "cached":
		b.WriteString("⚡ TorBox\n")
	case "uncached":
		if hu {
			b.WriteString("⏳ Először letöltődik a TorBoxra\n")
		} else {
			b.WriteString("⏳ Downloads on TorBox first\n")
		}
	}
	if in.IsSpeculated {
		if hu {
			b.WriteString("⚠️ Bizonytalan forrás ⚠️\nEz lehet egy másik torrent!\n")
		} else {
			b.WriteString("⚠️ Speculated source ⚠️\nThis might be a different torrent!\n")
		}
	}
	if in.IsRecommended && !in.IsSpeculated {
		if hu {
			b.WriteString("⭐️ Ajánlott\n")
		} else {
			b.WriteString("⭐️ Recommended\n")
		}
	}
	b.WriteString(languageEmoji[in.TorrentLanguage] + " | " + in.Resolution + " | " + FormatBytes(in.FileSize) + "\n")
	b.WriteString(in.FileName + "\n")
	b.WriteString("⬆️ " + strconv.Itoa(in.Seeders))
	return b.String()
}
