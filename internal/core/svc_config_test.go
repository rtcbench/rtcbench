package core

import "testing"

func TestCameraConfigSVCLadder(t *testing.T) {
	for _, tc := range []struct {
		ladder *string
		want   string
	}{
		{stringPtr("/test-videos/ladder"), "/test-videos/ladder"},
		{stringPtr(""), ""},
		{nil, ""},
	} {
		yc := &YAMLCameraConfig{
			PerRoom:    intPtr(1),
			FileType:   stringPtr("ivf"),
			VideoCodec: stringPtr("vp9"),
			Directory:  stringPtr("/test-videos"),
			SVC:        &YAMLSVCCamConfig{Ladder: tc.ladder},
		}
		if got := yc.mustConvert().SVC; got.Ladder != tc.want || got.Mode != "auto" {
			t.Fatalf("ladder %v: got %+v", tc.ladder, got)
		}
	}
}
