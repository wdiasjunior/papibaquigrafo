package src

import (
  "bytes"
  "encoding/json"
  "fmt"
  "net/http"
  "net/http/httptest"
  "os"
  "path/filepath"
  "sync/atomic"
  "testing"
)

// Real bytes: the first 12 of page 1 of KC_0047400000100011_E as the CDN
// served them on 2026-12-08, with that page's drmHash. 12 bytes also checks
// the 8 byte key wraps around.
func TestXorComicWalker(t *testing.T) {
  scrambled := []byte{0xfb, 0x61, 0x6a, 0xda, 0xa0, 0x25, 0xee, 0xe6, 0xfe, 0x6d, 0x6e, 0xcc}
  manuscript := comicWalkerManuscript{DrmMode: "xor", DrmHash: "a9282c9ce088ece6"}

  decoded, err := decodePageComicWalker(scrambled, manuscript)
  if err != nil {
    t.Fatalf("decode failed: %v", err)
  }
  if want := []byte("RIFF\x40\xad\x02\x00WEBP"); !bytes.Equal(decoded, want) {
    t.Fatalf("decoded %q, want %q", decoded, want)
  }
  if ext := imageExtComicWalker(decoded); ext != "webp" {
    t.Fatalf("decoded page sniffed as %q, want webp", ext)
  }
}

func TestDecodePageModesComicWalker(t *testing.T) {
  raw := []byte("anything")
  if decoded, err := decodePageComicWalker(raw, comicWalkerManuscript{DrmMode: "raw"}); err != nil || !bytes.Equal(decoded, raw) {
    t.Fatalf("raw mode must pass bytes through, got %q %v", decoded, err)
  }

  for _, manuscript := range []comicWalkerManuscript{
    {DrmMode: "aes", DrmHash: "a9282c9ce088ece6"},
    {DrmMode: "xor", DrmHash: "a9282c"},
    {DrmMode: "xor", DrmHash: "zz282c9ce088ece6"},
  } {
    if _, err := decodePageComicWalker(nil, manuscript); err == nil {
      t.Fatalf("%+v must be rejected", manuscript)
    }
  }
}

func TestImageExtComicWalker(t *testing.T) {
  cases := map[string]string{
    "RIFF\x00\x00\x00\x00WEBPVP8X": "webp",
    "\xff\xd8\xff\xe0rest":          "jpg",
    "\x89PNG\r\n\x1a\nrest":         "png",
    "RIFF\x00\x00\x00\x00WAVE":     "",
    "\xfbaj\xda":                    "",
    "":                              "",
  }
  for data, want := range cases {
    if got := imageExtComicWalker([]byte(data)); got != want {
      t.Fatalf("imageExt(%q) = %q, want %q", data, got, want)
    }
  }
}

func TestParseInputComicWalker(t *testing.T) {
  cases := []struct {
    input string
    want  comicWalkerTarget
  }{
    {
      "https://comic-walker.com/detail/KC_000353_S/episodes/KC_0003530000100012_E?episodeType=comics",
      comicWalkerTarget{WorkCode: "KC_000353_S", EpisodeCode: "KC_0003530000100012_E", EpisodeType: "comics"},
    },
    {
      "https://comic-walker.com/detail/KC_004740_S/episodes/KC_0047400000100011_E?episodeType=first",
      comicWalkerTarget{WorkCode: "KC_004740_S", EpisodeCode: "KC_0047400000100011_E", EpisodeType: "first"},
    },
    {
      "https://comic-walker.com/detail/KC_004740_S/episodes/KC_0047400000100011_E",
      comicWalkerTarget{WorkCode: "KC_004740_S", EpisodeCode: "KC_0047400000100011_E", EpisodeType: "first"},
    },
    {
      "https://comic-walker.com/detail/KC_003127_S",
      comicWalkerTarget{WorkCode: "KC_003127_S", EpisodeType: "first"},
    },
    {
      "https://comic-walker.com/detail/KC_003127_S/",
      comicWalkerTarget{WorkCode: "KC_003127_S", EpisodeType: "first"},
    },
    {
      "KC_003127_S",
      comicWalkerTarget{WorkCode: "KC_003127_S", EpisodeType: "first"},
    },
  }
  for _, c := range cases {
    got, err := parseInputComicWalker(c.input)
    if err != nil {
      t.Fatalf("parse(%q) failed: %v", c.input, err)
    }
    if got != c.want {
      t.Fatalf("parse(%q) = %+v, want %+v", c.input, got, c.want)
    }
  }

  for _, bad := range []string{"https://comic-walker.com/", "https://mangadex.org/title/x", "not a link"} {
    if _, err := parseInputComicWalker(bad); err == nil {
      t.Fatalf("parse(%q) must fail", bad)
    }
  }
}

func TestChapterFolderComicWalker(t *testing.T) {
  episode := comicWalkerEpisode{Title: "野犬夜曲 ろくでもない犬の唄"}
  episode.Internal.EpisodeNo = 1

  work := comicWalkerWork{Episodes: []comicWalkerEpisode{episode}}
  if got := chapterFolderComicWalker(work, episode); got != "Ch.1 - 野犬夜曲 ろくでもない犬の唄" {
    t.Fatalf("regular episode folder = %q", got)
  }

  work.IsOneShot = true
  if got := chapterFolderComicWalker(work, episode); got != "Oneshot" {
    t.Fatalf("oneshot folder = %q", got)
  }

  // a "oneshot" with several episodes must not put them all in one folder
  work.Episodes = append(work.Episodes, episode)
  if got := chapterFolderComicWalker(work, episode); got == "Oneshot" {
    t.Fatalf("multi-episode oneshot collapsed into %q", got)
  }

  slashed := comicWalkerEpisode{Title: "前編/後編 "}
  slashed.Internal.EpisodeNo = 2
  if got := chapterFolderComicWalker(comicWalkerWork{}, slashed); got != "Ch.2 - 前編-後編" {
    t.Fatalf("slash not sanitized: %q", got)
  }
}

// The signed image links expire about an hour after the viewer call. A 403
// from the CDN must fetch fresh links and retry the same page - never skip it.
func TestRefreshesExpiredLinksComicWalker(t *testing.T) {
  page := []byte("RIFF\x10\x00\x00\x00WEBPVP8 payload")
  hash := "a9282c9ce088ece6"
  key, _ := keyComicWalker(hash)
  scrambled := xorComicWalker(page, key)

  var viewerCalls, imageCalls int32
  var server *httptest.Server
  server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    switch r.URL.Path {
    case "/api/contents/viewer":
      if r.Header.Get("User-Agent") != userAgentComicWalker {
        w.WriteHeader(403)
        return
      }
      if r.URL.Query().Get("imageSizeType") != imageSizeComicWalker {
        w.WriteHeader(400)
        return
      }
      generation := atomic.AddInt32(&viewerCalls, 1)
      json.NewEncoder(w).Encode(comicWalkerViewerResponse{Manuscripts: []comicWalkerManuscript{{
        Page:        1,
        DrmMode:     "xor",
        DrmHash:     hash,
        DrmImageURL: fmt.Sprintf("%s/img/1.webp?gen=%d", server.URL, generation),
      }}})
    case "/img/1.webp":
      atomic.AddInt32(&imageCalls, 1)
      // links from the first viewer call have "expired"
      if r.URL.Query().Get("gen") == "1" {
        w.WriteHeader(403)
        return
      }
      w.Write(scrambled)
    default:
      w.WriteHeader(404)
    }
  }))
  defer server.Close()

  oldBase, oldRoot, oldAuthor, oldDelay := baseURLComicWalker, downloadsRoot, authorSubDir, retryDelayComicWalker
  baseURLComicWalker, downloadsRoot, authorSubDir, retryDelayComicWalker = server.URL, t.TempDir(), "", 0
  defer func() {
    baseURLComicWalker, downloadsRoot, authorSubDir, retryDelayComicWalker = oldBase, oldRoot, oldAuthor, oldDelay
  }()

  episode := comicWalkerEpisode{ID: "ep", Code: "KC_TEST_E", Title: "Test"}
  episode.Internal.EpisodeNo = 1
  work := &comicWalkerWork{Folder: "Work", Episodes: []comicWalkerEpisode{episode}}

  if err := getChapterImagesComicWalker(work, episode); err != nil {
    t.Fatalf("download failed: %v", err)
  }

  written, err := os.ReadFile(filepath.Join(downloadsRoot, "Work", "Ch.1 - Test", "001.webp"))
  if err != nil {
    t.Fatalf("page not written: %v", err)
  }
  if !bytes.Equal(written, page) {
    t.Fatalf("written page %q, want the unscrambled %q", written, page)
  }
  if viewerCalls != 2 || imageCalls != 2 {
    t.Fatalf("expected 2 viewer calls and 2 image calls, got %d and %d", viewerCalls, imageCalls)
  }
}

// An unknown scrambling scheme can't be retried away - it must stop before
// creating the chapter folder instead of writing noise into it
func TestUnknownDrmModeStopsComicWalker(t *testing.T) {
  server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    json.NewEncoder(w).Encode(comicWalkerViewerResponse{Manuscripts: []comicWalkerManuscript{{
      Page: 1, DrmMode: "aes", DrmHash: "a9282c9ce088ece6", DrmImageURL: "http://unused/",
    }}})
  }))
  defer server.Close()

  oldBase, oldRoot, oldAuthor := baseURLComicWalker, downloadsRoot, authorSubDir
  baseURLComicWalker, downloadsRoot, authorSubDir = server.URL, t.TempDir(), ""
  defer func() { baseURLComicWalker, downloadsRoot, authorSubDir = oldBase, oldRoot, oldAuthor }()

  episode := comicWalkerEpisode{ID: "ep", Code: "KC_TEST_E", Title: "Test"}
  work := &comicWalkerWork{Folder: "Work", Episodes: []comicWalkerEpisode{episode}}

  if err := getChapterImagesComicWalker(work, episode); err == nil {
    t.Fatalf("unknown drmMode must be an error")
  }
  if entries, _ := os.ReadDir(downloadsRoot); len(entries) != 0 {
    t.Fatalf("nothing should have been created, found %v", entries)
  }
}
