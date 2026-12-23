package show

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"songarooni/config"
	"songarooni/data"
)

func recvOrTimeout(t *testing.T, ch <-chan data.FeatureItem) string {
	t.Helper()
	select {
	case got := <-ch:
		return got.Path
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for a push on featureItemChan")
		return ""
	}
}

// writeSlideFile creates a real file under parentDir/subdir/name.
func writeSlideFile(t *testing.T, parentDir, subdir, name string) {
	t.Helper()
	dir := filepath.Join(parentDir, subdir)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
}

// resolveFixtures mimics LoadJSON's own resolve step (feature.Path =
// join(parentDir, feature.Dir), then GetFeatureItems) — Show no longer
// touches disk itself, so these tests must resolve their fixtures the same
// way LoadJSON would before handing the deck to Slideshow. A fixture whose
// directory doesn't exist (commercials/logo/candid left deliberately
// uncreated) is kept with empty FeatureItems rather than failing the
// test — that's the legitimately-empty-category case cycle() itself skips.
func resolveFixtures(t *testing.T, parentDir string, featureData data.Data, defaultLength time.Duration) data.Data {
	t.Helper()
	for i := range featureData.Features {
		featureData.Features[i].Path = filepath.Join(parentDir, featureData.Features[i].Dir)
		_ = featureData.Features[i].GetFeatureItems(defaultLength, nil)
	}
	return featureData
}

func TestShowPushesFirstSlideImmediately(t *testing.T) {
	parentDir := t.TempDir()
	// A single file, deliberately — GetFeatureItems shuffles the deck, so
	// a multi-file fixture can't assert on which one comes first.
	writeSlideFile(t, parentDir, "song-one", "a.png")

	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"},
		},
	}, time.Duration(1000)*time.Millisecond)
	s := New(config.Config{MediaDir: parentDir, SlideIntervalSeconds: time.Duration(1000) * time.Millisecond, ControlPanelPort: 8080}, &featureData)

	s.Show(1)

	want := filepath.Join("song-one", "a.png")
	if got := recvOrTimeout(t, s.featureItemChan); got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

// A second Show call (a new song, Default, or the logo) must cancel
// whatever deck was previously cycling rather than leaving it running
// alongside the new one — see Show's own doc comment.
func TestShowCancelsPreviousCycle(t *testing.T) {
	parentDir := t.TempDir()
	writeSlideFile(t, parentDir, "song-one", "a.png")
	writeSlideFile(t, parentDir, "song-two", "x.png")

	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"},
			{ID: 2, Dir: "song-two"},
		},
	}, time.Duration(1000)*time.Millisecond)
	s := New(config.Config{MediaDir: parentDir, SlideIntervalSeconds: time.Duration(1000) * time.Millisecond, ControlPanelPort: 8080}, &featureData)

	s.Show(1)
	recvOrTimeout(t, s.featureItemChan) // consume song 1's first push

	s.Show(2)
	want := filepath.Join("song-two", "x.png")
	if got := recvOrTimeout(t, s.featureItemChan); got != want {
		t.Fatalf("expected the new deck's slide %q, got %q", want, got)
	}
}

// An id not in dataMap must no-op safely — no push, no panic — rather
// than cycling a zero-length deck.
func TestShowHandlesUnknownID(t *testing.T) {
	s := New(config.Config{ControlPanelPort: 8080}, &data.Data{})

	s.Show(999) // must not panic

	select {
	case got := <-s.featureItemChan:
		t.Fatalf("expected no push for an unknown id, got %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// A missing main-deck directory must fail safely — no push, and
// critically, no panic. cycle() guards against this explicitly since a
// zero-length deck would otherwise panic on deck[0].
func TestShowDoesNotPanicOrCycleWhenMainDeckMissing(t *testing.T) {
	parentDir := t.TempDir()
	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"}, // deliberately never created on disk
		},
	}, time.Second)
	s := New(config.Config{MediaDir: parentDir, SlideIntervalSeconds: time.Second, ControlPanelPort: 8080}, &featureData)

	s.Show(1) // must not panic

	select {
	case got := <-s.featureItemChan:
		t.Fatalf("expected no push since the main deck failed to resolve, got %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// Commercials/Logo/Candid are all allowed to be legitimately empty — that
// must not take the main deck down with it.
func TestShowStillDisplaysMainDeckWhenCommercialsAndLogoAreEmpty(t *testing.T) {
	parentDir := t.TempDir()
	writeSlideFile(t, parentDir, "song-one", "a.png")

	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"},
			{ID: 100, Dir: "commercials-dir-never-created", Category: "commercials"},
			{ID: 200, Dir: "logo-dir-never-created", Category: "logo"},
			{ID: 300, Dir: "candid-dir-never-created", Category: "candid"},
		},
	}, time.Second)
	s := New(config.Config{MediaDir: parentDir, SlideIntervalSeconds: time.Second, ControlPanelPort: 8080}, &featureData)

	s.Show(1)

	want := filepath.Join("song-one", "a.png")
	if got := recvOrTimeout(t, s.featureItemChan); got != want {
		t.Fatalf("expected the main deck's slide despite empty commercials/logo/candid, got %q", got)
	}
}

// Candid interleaves into the main deck exactly like Commercials/Logo —
// confirm it actually gets pushed, on the frequency boundary.
func TestShowInterleavesCandid(t *testing.T) {
	parentDir := t.TempDir()
	writeSlideFile(t, parentDir, "song-one", "a.png")
	writeSlideFile(t, parentDir, "candid", "c1.jpg")

	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"},
			{ID: 2, Dir: "candid", Category: "candid"},
			{ID: 100, Dir: "commercials-dir-never-created", Category: "commercials"},
			{ID: 200, Dir: "logo-dir-never-created", Category: "logo"},
			{ID: 300, Dir: "candid-dir-never-created", Category: "candid"},
		},
	}, 0)

	s := New(config.Config{MediaDir: parentDir, ControlPanelPort: 8080}, &featureData)

	s.Show(1)

	wantMain :=  filepath.Join("song-one", "a.png")
	if got := recvOrTimeout(t, s.featureItemChan); got != wantMain {
		t.Fatalf("expected the main deck's slide first, got %q", got)
	}
	s.Show(2)
	// displayData waits up to maxRevealWait for an advance POST that
	// never arrives in this unit test before the next push — give it
	// generous margin beyond that (plus crossfadePadding) rather than the
	// default 1s recvOrTimeout allows.
	select {
	case got := <-s.featureItemChan:
		wantCandid :=filepath.Join("candid", "c1.jpg")
		if got.Path != wantCandid {
			t.Fatalf("expected the interleaved candid slide %q, got %q", wantCandid, got)
		}
	case <-time.After(maxRevealWait + crossfadePadding + 3*time.Second):
		t.Fatal("timed out waiting for the interleaved candid push")
	}
}

// logoEvery/commercialEvery/candidEvery of 0 means "disabled" (see
// config.go's doc comments) — i % 0 panics, so cycle() must check this
// before the modulo, not rely on len(...) > 0 alone to skip it.
func TestShowDoesNotPanicWhenFrequenciesAreZero(t *testing.T) {
	parentDir := t.TempDir()
	writeSlideFile(t, parentDir, "/song-one", "a.png")

	featureData := resolveFixtures(t, parentDir, data.Data{
		Features: []data.Feature{
			{ID: 1, Dir: "song-one"},
			{ID: 100, Dir: "commercials-dir-never-created", Category: "commercials"},
			{ID: 200, Dir: "logo-dir-never-created", Category: "logo"},
			{ID: 300, Dir: "candid-dir-never-created", Category: "candid"},
		},
	}, time.Millisecond)
	s := New(config.Config{MediaDir: parentDir, SlideIntervalSeconds: time.Millisecond, ControlPanelPort: 8080}, &featureData)

	s.Show(1) // must not panic on the first (or any) iteration

	want :=filepath.Join("song-one", "a.png")
	if got := recvOrTimeout(t, s.featureItemChan); got != want {
		t.Fatalf("expected the main deck's slide, got %q", got)
	}
}
