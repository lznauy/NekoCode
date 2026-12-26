package styles

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestShimmerTextPreservesTextAndWidth(t *testing.T) {
	for _, text := range []string{"思考中", "Running task", "Compacting context..."} {
		wantW := ansi.StringWidth(text)
		f0 := ShimmerText(text, 0, true)
		f2 := ShimmerText(text, 2, true)
		if ansi.Strip(f0) != text || ansi.Strip(f2) != text {
			t.Fatalf("shimmer altered plain text: %q / %q", ansi.Strip(f0), ansi.Strip(f2))
		}
		if ansi.StringWidth(f0) != wantW || ansi.StringWidth(f2) != wantW {
			t.Fatalf("shimmer altered width: got %d/%d, want %d", ansi.StringWidth(f0), ansi.StringWidth(f2), wantW)
		}
		if f0 == f2 {
			t.Fatalf("shimmer did not advance between steps for %q", text)
		}
	}
}

func TestPulseDotProgressBarAndCatFaceConstantWidth(t *testing.T) {
	sty := DefaultStyles()
	for frame := 0; frame < 55; frame++ {
		if w := ansi.StringWidth(PulseDot(frame, sty.Teal, sty.Subtle)); w != 1 {
			t.Fatalf("frame %d: PulseDot width = %d, want 1", frame, w)
		}
		if w := ansi.StringWidth(ProgressBar(2, 5, 6, frame, &sty)); w != 6 {
			t.Fatalf("frame %d: ProgressBar width = %d, want 6", frame, w)
		}
		if w := ansi.StringWidth(ProgressBar(5, 5, 6, frame, &sty)); w != 6 {
			t.Fatalf("frame %d: complete ProgressBar width = %d, want 6", frame, w)
		}
	}
	normal := ansi.Strip(CatFace(0, &sty))
	blink := ansi.Strip(CatFace(48, &sty))
	if normal == blink {
		t.Fatalf("CatFace did not blink: %q", normal)
	}
	if ansi.StringWidth(normal) != ansi.StringWidth(blink) {
		t.Fatalf("CatFace blink changed width: %q vs %q", normal, blink)
	}
}
