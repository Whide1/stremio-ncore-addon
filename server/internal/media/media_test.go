package media

import "testing"

func TestType(t *testing.T) {
	if !Movie.Valid() || !Series.Valid() || Type("tv").Valid() || Type("").Valid() {
		t.Fatal("unexpected Valid results")
	}
}

func TestIsSupported(t *testing.T) {
	for _, p := range []string{"a.mkv", "a.MKV", "dir/a.Mp4", "a.avi", "a.wmv", "a.vp8", "a.mov", "a.mpg", "a.m3u8", "a.webm", "a.flac", "a.mp3", "a.wav", "a.wma", "a.aac", "a.ogg"} {
		if !IsSupported(p) {
			t.Errorf("%q should be supported", p)
		}
	}
	for _, p := range []string{"a.nfo", "a.srt", "mkv", "a.mkv.txt", "a.jpg", ""} {
		if IsSupported(p) {
			t.Errorf("%q should not be supported", p)
		}
	}
}
