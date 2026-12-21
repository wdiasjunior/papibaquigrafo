package src

import (
  "bytes"
  "compress/flate"
  "crypto/aes"
  "crypto/cipher"
  "encoding/hex"
  "encoding/json"
  "net/http"
  "net/http/httptest"
  "strings"
  "testing"
  "time"
)

// Upstream's keys from 2026-12-18, long retired by the site but fine for
// pinning the algorithm. The vectors were worked out independently with
// Python's hmac module.
func testKeysMangaFire(t *testing.T) mangaFireKeys {
  t.Helper()
  sign, _ := hex.DecodeString("094a0f89c9824dc1c39867de5ad376c0173f4f48554d3bed808732de70132e96")
  data, _ := hex.DecodeString("b60ceae8b003f9d2e44e28cd96bc90b041c675b05a2062bbad46032ee2783ec7")

  return mangaFireKeys{prefix: "utl", sign: sign, data: data}
}

var testNowMangaFire = time.Unix(1797600000, 0)

func TestSignMangaFire(t *testing.T) {
  keys := testKeysMangaFire(t)

  cases := map[string]string{
    "/api/v2/titles/kwyvw": "utl.1s7q8.xHGMtTlfsDJNK7RL",
    "/api/v2/titles/kwyvw/chapters?language=en&limit=200&order=desc&page=1&with_total=1": "utl.1s7q8.m-_vZb_JXHc2XnUT",
  }
  for target, want := range cases {
    if got := signMangaFire(keys, target, testNowMangaFire); got != want {
      t.Errorf("signMangaFire(%q)\n got %q\nwant %q", target, got, want)
    }
  }

  // The period is the ten minute slot, in base 36
  if got := signMangaFire(keys, "/x", time.Unix(1797600599, 0)); !strings.HasPrefix(got, "utl.1s7q8.") {
    t.Errorf("last second of the slot signed as %q", got)
  }
  if got := signMangaFire(keys, "/x", time.Unix(1797600600, 0)); !strings.HasPrefix(got, "utl.1s7q9.") {
    t.Errorf("first second of the next slot signed as %q", got)
  }
}

func TestAPIURL(t *testing.T) {
  keys := testKeysMangaFire(t)

  // params go out sorted by key and signed with the /api/v2 prefix, vrf last
  got := apiRequestURLMangaFire(baseURLMangaFire, "/titles/kwyvw/chapters", [][2]string{
    {"with_total", "1"},
    {"language", "en"},
    {"page", "1"},
    {"limit", "200"},
    {"order", "desc"},
  }, keys, testNowMangaFire)

  want := "https://mangafire.to/api/v2/titles/kwyvw/chapters?language=en&limit=200&order=desc&page=1&with_total=1&vrf=utl.1s7q8.m-_vZb_JXHc2XnUT"
  if got != want {
    t.Errorf("apiRequestURLMangaFire()\n got %q\nwant %q", got, want)
  }

  gotNoParams := apiRequestURLMangaFire(baseURLMangaFire, "/titles/kwyvw", nil, keys, testNowMangaFire)
  wantNoParams := "https://mangafire.to/api/v2/titles/kwyvw?vrf=utl.1s7q8.xHGMtTlfsDJNK7RL"
  if gotNoParams != wantNoParams {
    t.Errorf("apiRequestURLMangaFire(no params)\n got %q\nwant %q", gotNoParams, wantNoParams)
  }
}

// What the key reader prints, and what it must refuse
func TestParseKeys(t *testing.T) {
  keys, err := parseKeysMangaFire([]byte(`{"prefix":"3kz","sign":"76fee65af04911d79730a93585b31cc4efd99da4c9b733eedb877e9af6b1cd40","data":"80cad9780763df4f94142f95a3e38fc54da265319c7c07e0bef593a553625e75"}` + "\n"))
  if err != nil {
    t.Fatal(err)
  }
  if keys.prefix != "3kz" || len(keys.sign) != 32 || len(keys.data) != 32 {
    t.Errorf("unexpected keys %+v", keys)
  }

  for _, bad := range []string{
    ``,
    `not json`,
    `{"prefix":"","sign":"76fee65af04911d79730a93585b31cc4efd99da4c9b733eedb877e9af6b1cd40","data":"80cad9780763df4f94142f95a3e38fc54da265319c7c07e0bef593a553625e75"}`,
    `{"prefix":"3kz","data":"80cad9780763df4f94142f95a3e38fc54da265319c7c07e0bef593a553625e75"}`,
    `{"prefix":"3kz","sign":"76fe","data":"80cad9780763df4f94142f95a3e38fc54da265319c7c07e0bef593a553625e75"}`,
  } {
    if _, err := parseKeysMangaFire([]byte(bad)); err == nil {
      t.Errorf("accepted %q", bad)
    }
  }
}

// x-enc bodies: a 12 byte nonce, then AES-GCM over raw deflate
func sealBodyMangaFire(t *testing.T, _key []byte, _plain string) []byte {
  t.Helper()
  var deflated bytes.Buffer
  writer, _ := flate.NewWriter(&deflated, flate.BestCompression)
  writer.Write([]byte(_plain))
  writer.Close()

  block, err := aes.NewCipher(_key)
  if err != nil {
    t.Fatal(err)
  }
  gcm, _ := cipher.NewGCM(block)
  nonce := []byte("0123456789ab")

  return append(nonce, gcm.Seal(nil, nonce, deflated.Bytes(), nil)...)
}

func TestDecryptBody(t *testing.T) {
  keys := testKeysMangaFire(t)
  plain := `{"data":{"title":"The Moon on a Rainy Night","languages":["en","pt-br"]}}`

  got, err := decryptBodyMangaFire(sealBodyMangaFire(t, keys.data, plain), keys.data)
  if err != nil {
    t.Fatal(err)
  }
  if string(got) != plain {
    t.Errorf("got %q", got)
  }

  if _, err := decryptBodyMangaFire(sealBodyMangaFire(t, keys.data, plain), keys.sign); err == nil {
    t.Error("decrypted with the wrong key")
  }
  if _, err := decryptBodyMangaFire([]byte("short"), keys.data); err == nil {
    t.Error("accepted a body shorter than the nonce")
  }
}

func TestHid(t *testing.T) {
  cases := map[string]string{
    "https://mangafire.to/title/kwyvw-nikaidou-kou-tanpenshuu-arigatou-tte-itte":            "kwyvw",
    "kwyvw-nikaidou-kou-tanpenshuu-arigatou-tte-itte":                                       "kwyvw",
    "https://mangafire.to/title/kwyvw-nikaidou-kou-tanpenshuu-arigatou-tte-itte/":           "kwyvw",
    "https://mangafire.to/title/kwyvw-nikaidou-kou-tanpenshuu-arigatou-tte-itte/chapter/302": "302",
    "https://mangafire.to/manga/kin-no-itoo.8wz3":                                           "8wz3",
    "kin-no-itoo.8wz3":                                                                      "8wz3",
    "kwyvw":                                                                                 "kwyvw",
    "":                                                                                      "",
  }

  for input, want := range cases {
    if got := hidMangaFire(input); got != want {
      t.Errorf("hidMangaFire(%q) = %q, want %q", input, got, want)
    }
  }
}

func TestTrimChapterNumber(t *testing.T) {
  cases := map[string]string{"7.0": "7", "10.5": "10.5", "7": "7"}

  for input, want := range cases {
    if got := trimChapterNumberMangaFire(input); got != want {
      t.Errorf("trimChapterNumberMangaFire(%q) = %q, want %q", input, got, want)
    }
  }
}

// The real page list, as returned by /api/v2/chapters/{id} (trimmed)
func TestParsePages(t *testing.T) {
  body := `{"data":{"id":"z5oemmv","number":53.2,"name":"After School","language":"en","type":"unofficial","title":{"id":"02z63","languages":["en","es-la","fr","pt-br"]},"pages":{"items":[{"url":"https://l1n.mfcdn1.xyz/mf/aaa/h/p.jpg","width":1125,"height":1600},{"url":"https://l1n.mfcdn1.xyz/mf/bbb/h/p.jpg","width":2250,"height":1600}]}}}`

  var pages mangaFirePagesResponse
  if err := json.Unmarshal([]byte(body), &pages); err != nil {
    t.Fatal(err)
  }
  if len(pages.Data.Pages.Items) != 2 {
    t.Fatalf("got %d pages, want 2", len(pages.Data.Pages.Items))
  }
  if pages.Data.Pages.Items[0].URL != "https://l1n.mfcdn1.xyz/mf/aaa/h/p.jpg" {
    t.Errorf("unexpected url %q", pages.Data.Pages.Items[0].URL)
  }
}

// The real chapter list, as returned by /api/v2/titles/{hid}/chapters (trimmed)
func TestParseChapters(t *testing.T) {
  body := `{"data":[{"id":"nx096d0","number":49.2,"name":"Amor mútuo","volume":13,"language":"pt-br","type":"official","created_at":1785522679,"updated_at":1785522679},{"id":"r06e7p2","number":49,"name":"","volume":13,"language":"pt-br","type":"unofficial","created_at":1796767213,"updated_at":1796767213}],"meta":{"page":1,"limit":2,"has_more":true,"total":59,"last_page":30,"language":"pt-br"}}`

  var chapters mangaFireChaptersResponse
  if err := json.Unmarshal([]byte(body), &chapters); err != nil {
    t.Fatal(err)
  }
  if len(chapters.Data) != 2 {
    t.Fatalf("got %d chapters, want 2", len(chapters.Data))
  }
  if chapters.Data[0].ID != "nx096d0" || chapters.Data[0].Number.String() != "49.2" || chapters.Data[0].Language != "pt-br" {
    t.Errorf("unexpected chapter %+v", chapters.Data[0])
  }
  if trimChapterNumberMangaFire(chapters.Data[1].Number.String()) != "49" {
    t.Errorf("unexpected number %q", chapters.Data[1].Number.String())
  }
  if chapters.Data[0].Type != "official" || chapters.Data[1].Type != "unofficial" {
    t.Errorf("unexpected types %q, %q", chapters.Data[0].Type, chapters.Data[1].Type)
  }
  if chapters.Meta.LastPage != 30 {
    t.Errorf("last page %d, want 30", chapters.Meta.LastPage)
  }
}

// The languages come from the title's details: the chapter list falls back on
// English when it is not told which one
func TestDetailsLanguages(t *testing.T) {
  server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    w.Write([]byte(`{"data":{"id":"02z63","title":"The Moon on a Rainy Night","languages":["pt-br","en","fr","es-la"]}}`))
  }))
  t.Cleanup(server.Close)
  client := &mangaFireClient{http: server.Client(), baseURL: server.URL, keys: testKeysMangaFire(t)}

  title, languages, err := getMangaDetailsMangaFire(client, "02z63")
  if err != nil {
    t.Fatal(err)
  }
  if title != "The Moon on a Rainy Night" {
    t.Errorf("title %q", title)
  }
  want := []MangaFireLanguage{{"EN", "English"}, {"ES-LA", "Spanish (LATAM)"}, {"FR", "French"}, {"PT-BR", "Portuguese (Br)"}}
  if len(languages) != len(want) {
    t.Fatalf("got %+v, want %+v", languages, want)
  }
  for i := range want {
    if languages[i] != want[i] {
      t.Errorf("language %d: got %+v, want %+v", i, languages[i], want[i])
    }
  }
}

// A missing title and a missing route are both 404, but only one of them is
// the manga's fault
func TestNotFoundTellsTitleFromRoute(t *testing.T) {
  body := ""
  server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    w.Header().Set("Content-Type", "application/json")
    w.WriteHeader(404)
    w.Write([]byte(body))
  }))
  t.Cleanup(server.Close)
  client := &mangaFireClient{http: server.Client(), baseURL: server.URL, keys: testKeysMangaFire(t)}

  body = `{"message":"No query results for model [App\\Models\\Title] nope0"}`
  if _, _, err := getMangaDetailsMangaFire(client, "nope0"); err == nil || err.Error() != "no manga found with id nope0" {
    t.Errorf("missing title gave %v", err)
  }

  body = `{"message":"The route api/v2/titles/nope0 could not be found."}`
  _, _, err := getMangaDetailsMangaFire(client, "nope0")
  if err == nil || strings.Contains(err.Error(), "no manga found") || !strings.Contains(err.Error(), "could not be found") {
    t.Errorf("missing route gave %v", err)
  }
}

// One language can hold the same chapter once per source
func TestSourcesMangaFire(t *testing.T) {
  chapterList := sortChaptersMangaFire([]ChapterMangaFire{
    {ChapterID: "1", ChapterNumber: 2, ChapterType: "unofficial"},
    {ChapterID: "2", ChapterNumber: 1, ChapterType: "unofficial"},
    {ChapterID: "3", ChapterNumber: 1, ChapterType: "official"},
    {ChapterID: "4", ChapterNumber: 3, ChapterType: ""},
  })

  // Duplicated numbers come out official first
  if chapterList[0].ChapterID != "3" || chapterList[1].ChapterID != "2" {
    t.Errorf("unexpected order %+v", chapterList)
  }

  sources := sourcesMangaFire(chapterList)
  want := []MangaFireSource{
    {"official", "Official", 1},
    {"unknown", "Unknown", 1},
    {"unofficial", "Unofficial", 2},
  }
  if len(sources) != len(want) {
    t.Fatalf("got %+v, want %+v", sources, want)
  }
  for i := range want {
    if sources[i] != want[i] {
      t.Errorf("source %d: got %+v, want %+v", i, sources[i], want[i])
    }
  }
}

func TestFilterChaptersByType(t *testing.T) {
  chapterList := []ChapterMangaFire{
    {ChapterID: "1", ChapterNumber: 1, ChapterType: "official"},
    {ChapterID: "2", ChapterNumber: 1, ChapterType: "unofficial"},
    {ChapterID: "3", ChapterNumber: 2, ChapterType: "unofficial"},
  }

  filtered := filterChaptersByTypeMangaFire(chapterList, "unofficial")
  if len(filtered) != 2 || filtered[0].ChapterID != "2" || filtered[1].ChapterID != "3" {
    t.Errorf("unexpected chapters %+v", filtered)
  }
  if len(filterChaptersByTypeMangaFire(chapterList, "official")) != 1 {
    t.Errorf("official filter should keep one chapter")
  }
}

////////////////////////////////////////////////////////////////////////////////
// route selection
////////////////////////////////////////////////////////////////////////////////

type routeTestServerMangaFire struct {
  *httptest.Server
  requests []*http.Request
}

// A stand in for mangafire.to: _accept decides, per request, whether it is
// answered or refused with a Cloudflare style 403
func newRouteTestServerMangaFire(t *testing.T, _accept func(*http.Request) bool) *routeTestServerMangaFire {
  t.Helper()
  server := &routeTestServerMangaFire{}
  server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    server.requests = append(server.requests, r)
    if !_accept(r) {
      w.Header().Set("cf-mitigated", "challenge")
      w.WriteHeader(403)
      w.Write([]byte("<html><title>Just a moment...</title></html>"))
      return
    }
    w.Write([]byte(`{"data":{"title":"ok"}}`))
  }))
  t.Cleanup(server.Close)

  return server
}

func newRouteTestClientMangaFire(t *testing.T, _server *routeTestServerMangaFire, _cookies func() (string, string)) *mangaFireClient {
  t.Helper()
  t.Setenv("PAPIBAQUIGRAFO_MF_CLEARANCE", "")
  t.Setenv("PAPIBAQUIGRAFO_MF_WAF_PASS", "")

  return &mangaFireClient{
    http:             _server.Client(),
    baseURL:          _server.URL,
    firefoxUserAgent: "firefox-ua",
    cookieSource:     _cookies,
    keys:             testKeysMangaFire(t),
    keySource: func(bool) (mangaFireKeys, error) {
      t.Error("read the signing keys again for no reason")
      return mangaFireKeys{}, nil
    },
  }
}

func hasCookieMangaFire(_r *http.Request, _clearance string) bool {
  cookie, err := _r.Cookie("cf_clearance")
  return err == nil && cookie.Value == _clearance
}

// The plain route goes first: when it answers, Firefox is never even looked at
func TestPlainRouteFirst(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(*http.Request) bool { return true })
  cookieReads := 0
  client := newRouteTestClientMangaFire(t, server, func() (string, string) {
    cookieReads++
    return "abc", "1.ff"
  })

  if _, _, err := client.apiGet("/titles/kwyvw", nil); err != nil {
    t.Fatal(err)
  }
  if cookieReads != 0 {
    t.Errorf("read the Firefox cookies %d times before the plain route had failed", cookieReads)
  }
  if len(server.requests) != 1 {
    t.Fatalf("got %d requests, want 1", len(server.requests))
  }
  if _, err := server.requests[0].Cookie("cf_clearance"); err == nil {
    t.Error("the plain route sent a cookie")
  }
  if ua := server.requests[0].Header.Get("User-Agent"); ua != plainUserAgentMangaFire {
    t.Errorf("plain route user agent %q", ua)
  }
  if client.useCookies {
    t.Error("switched to the cookie route for no reason")
  }
}

// A refused plain request falls back on Firefox's cookies, paired with its user agent
func TestFallsBackOnFirefoxCookies(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(r *http.Request) bool { return hasCookieMangaFire(r, "abc") })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "abc", "1.ff" })

  body, _, err := client.apiGet("/titles/kwyvw", nil)
  if err != nil {
    t.Fatal(err)
  }
  if string(body) != `{"data":{"title":"ok"}}` {
    t.Errorf("unexpected body %q", body)
  }
  if len(server.requests) != 2 {
    t.Fatalf("got %d requests, want 2 (plain then cookies)", len(server.requests))
  }
  if _, err := server.requests[0].Cookie("cf_clearance"); err == nil {
    t.Error("the first request already carried a cookie")
  }
  if !hasCookieMangaFire(server.requests[1], "abc") {
    t.Error("the fallback request did not carry cf_clearance")
  }
  if cookie, err := server.requests[1].Cookie("waf_pass"); err != nil || cookie.Value != "1.ff" {
    t.Error("the fallback request did not carry waf_pass")
  }
  if ua := server.requests[1].Header.Get("User-Agent"); ua != "firefox-ua" {
    t.Errorf("fallback user agent %q, want Firefox's", ua)
  }
  if !client.useCookies {
    t.Error("did not stay on the cookie route")
  }
  if client.userAgent() != "firefox-ua" {
    t.Errorf("image downloads would use %q", client.userAgent())
  }
}

// No cookies to fall back on: the challenge is handed back so the caller parks on it
func TestChallengeWithoutCookiesIsReported(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(*http.Request) bool { return false })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "", "" })

  _, status, err := client.apiGet("/titles/kwyvw", nil)
  if !isChallengedMangaFire(err) {
    t.Fatalf("got %v (status %d), want a challenge", err, status)
  }
  if len(server.requests) != 1 {
    t.Errorf("got %d requests, want 1", len(server.requests))
  }
  if client.useCookies {
    t.Error("switched to the cookie route with no cookies")
  }
}

// On the cookie route a 403 means waf_pass turned over: the newer pair wins
func TestStaleCookiesRefreshed(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(r *http.Request) bool { return hasCookieMangaFire(r, "new") })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "new", "2.ff" })
  client.useCookies = true
  client.clearance = "old"
  client.wafPass = "1.ff"

  if _, _, err := client.apiGet("/titles/kwyvw", nil); err != nil {
    t.Fatal(err)
  }
  if len(server.requests) != 2 {
    t.Fatalf("got %d requests, want 2", len(server.requests))
  }
  if !hasCookieMangaFire(server.requests[1], "new") {
    t.Error("the retry did not carry the fresher cf_clearance")
  }
  if client.clearance != "new" || client.wafPass != "2.ff" || !client.useCookies {
    t.Errorf("client did not keep the fresher cookies: %+v", client)
  }
}

// Stale cookies, nothing fresher in Firefox, but the plain route answers again:
// go back to it rather than parking
func TestReturnsToPlainRouteWhenCookiesStale(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(r *http.Request) bool {
    _, err := r.Cookie("cf_clearance")
    return err != nil
  })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "old", "1.ff" })
  client.useCookies = true
  client.clearance = "old"
  client.wafPass = "1.ff"

  if _, _, err := client.apiGet("/titles/kwyvw", nil); err != nil {
    t.Fatal(err)
  }
  if len(server.requests) != 2 {
    t.Fatalf("got %d requests, want 2 (cookies then plain)", len(server.requests))
  }
  if _, err := server.requests[1].Cookie("cf_clearance"); err == nil {
    t.Error("the plain retry still carried a cookie")
  }
  if client.useCookies {
    t.Error("did not move back onto the plain route")
  }
  if client.userAgent() != plainUserAgentMangaFire {
    t.Errorf("image downloads would use %q", client.userAgent())
  }
}

// Stale cookies and the plain route refused too: the challenge is handed back unchanged
func TestBothRoutesRefusedIsReported(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(*http.Request) bool { return false })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "old", "1.ff" })
  client.useCookies = true
  client.clearance = "old"
  client.wafPass = "1.ff"

  _, _, err := client.apiGet("/titles/kwyvw", nil)
  if !isChallengedMangaFire(err) {
    t.Fatalf("got %v, want a challenge", err)
  }
  if len(server.requests) != 2 {
    t.Errorf("got %d requests, want 2 (cookies then plain)", len(server.requests))
  }
  if !client.useCookies {
    t.Error("left the cookie route even though the plain route was refused too")
  }
}

////////////////////////////////////////////////////////////////////////////////
// signing keys and the api's own 403s
////////////////////////////////////////////////////////////////////////////////

// The api answers in json, always - including its 403s
func jsonErrorMangaFire(w http.ResponseWriter, _status int, _body string) {
  w.Header().Set("Content-Type", "application/json")
  w.WriteHeader(_status)
  w.Write([]byte(_body))
}

func vrfPrefixMangaFire(r *http.Request) string {
  return strings.SplitN(r.URL.Query().Get("vrf"), ".", 2)[0]
}

// The keys are read off the site on the first request, not before
func TestKeysLoadedLazily(t *testing.T) {
  server := newRouteTestServerMangaFire(t, func(r *http.Request) bool { return vrfPrefixMangaFire(r) == "utl" })
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "", "" })
  client.keys = mangaFireKeys{}
  keyReads := 0
  client.keySource = func(bool) (mangaFireKeys, error) {
    keyReads++
    return testKeysMangaFire(t), nil
  }

  for i := 0; i < 2; i++ {
    if _, _, err := client.apiGet("/titles/kwyvw", nil); err != nil {
      t.Fatal(err)
    }
  }
  if keyReads != 1 {
    t.Errorf("read the keys %d times, want 1", keyReads)
  }
}

// The site rebuilds daily with new keys: key_retired means read them again
// and retry, and has nothing to do with Cloudflare
func TestKeyRetiredReloadsKeys(t *testing.T) {
  server := &routeTestServerMangaFire{}
  server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    server.requests = append(server.requests, r)
    if vrfPrefixMangaFire(r) != "new" {
      jsonErrorMangaFire(w, 403, `{"message":"This page is out of date. Reload it.","code":"key_retired"}`)
      return
    }
    w.Write([]byte(`{"data":{"title":"ok"}}`))
  }))
  t.Cleanup(server.Close)

  cookieReads := 0
  client := newRouteTestClientMangaFire(t, server, func() (string, string) {
    cookieReads++
    return "abc", "1.ff"
  })
  fresh := testKeysMangaFire(t)
  fresh.prefix = "new"
  keyReads := 0
  client.keySource = func(bool) (mangaFireKeys, error) {
    keyReads++
    return fresh, nil
  }

  body, _, err := client.apiGet("/titles/kwyvw", nil)
  if err != nil {
    t.Fatal(err)
  }
  if string(body) != `{"data":{"title":"ok"}}` {
    t.Errorf("unexpected body %q", body)
  }
  if keyReads != 1 || client.keys.prefix != "new" {
    t.Errorf("read the keys %d times (prefix now %q), want 1 and \"new\"", keyReads, client.keys.prefix)
  }
  if cookieReads != 0 || client.useCookies {
    t.Error("a retired key sent the client looking for Firefox's cookies")
  }
  if len(server.requests) != 2 {
    t.Errorf("got %d requests, want 2", len(server.requests))
  }
}

// A signature the api does not recognise at all is a signing bug, not
// Cloudflare: no cookie fallback, and the message says so
func TestInvalidTokenIsNotCloudflare(t *testing.T) {
  server := &routeTestServerMangaFire{}
  server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    server.requests = append(server.requests, r)
    jsonErrorMangaFire(w, 403, `{"message":"Invalid token.","code":"invalid_token"}`)
  }))
  t.Cleanup(server.Close)

  cookieReads := 0
  client := newRouteTestClientMangaFire(t, server, func() (string, string) {
    cookieReads++
    return "abc", "1.ff"
  })

  _, status, err := client.apiGet("/titles/kwyvw", nil)
  if err == nil || status != 403 {
    t.Fatalf("got %v (status %d), want a 403", err, status)
  }
  if isChallengedMangaFire(err) || cookieReads != 0 {
    t.Error("an invalid signature was taken for Cloudflare")
  }
  if !isSigningBrokenMangaFire(err) || !strings.Contains(describeFailureMangaFire(err), "signed") {
    t.Errorf("unhelpful message %q", describeFailureMangaFire(err))
  }
}

// captcha_required is the site's own captcha, which waf_pass proves was
// solved - Firefox's cookies are the way past it
func TestCaptchaRequiredFallsBack(t *testing.T) {
  server := &routeTestServerMangaFire{}
  server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    server.requests = append(server.requests, r)
    if !hasCookieMangaFire(r, "abc") {
      jsonErrorMangaFire(w, 403, `{"error":"captcha_required"}`)
      return
    }
    w.Write([]byte(`{"data":{"title":"ok"}}`))
  }))
  t.Cleanup(server.Close)
  client := newRouteTestClientMangaFire(t, server, func() (string, string) { return "abc", "1.ff" })

  if _, _, err := client.apiGet("/titles/kwyvw", nil); err != nil {
    t.Fatal(err)
  }
  if !client.useCookies || len(server.requests) != 2 {
    t.Errorf("did not fall back on the cookies (%d requests)", len(server.requests))
  }
}

// x-enc responses are decrypted on the way through
func TestEncryptedResponse(t *testing.T) {
  keys := testKeysMangaFire(t)
  plain := `{"data":{"title":"sealed"}}`
  server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    w.Header().Set("x-enc", "1")
    w.Write(sealBodyMangaFire(t, keys.data, plain))
  }))
  t.Cleanup(server.Close)
  client := &mangaFireClient{http: server.Client(), baseURL: server.URL, keys: keys}

  body, _, err := client.apiGet("/titles/kwyvw", nil)
  if err != nil {
    t.Fatal(err)
  }
  if string(body) != plain {
    t.Errorf("got %q", body)
  }
}
