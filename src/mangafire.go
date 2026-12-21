package src

import (
  "bytes"
  "compress/flate"
  "context"
  "crypto/aes"
  "crypto/cipher"
  "crypto/hmac"
  "crypto/sha256"
  "encoding/base64"
  "encoding/hex"
  "encoding/json"
  "errors"
  "fmt"
  "io/ioutil"
  "net/http"
  "net/url"
  "os"
  "os/exec"
  "path/filepath"
  "regexp"
  "sort"
  "strconv"
  "strings"
  "time"
)

const baseURLMangaFire = "https://mangafire.to"

const chapterPageSizeMangaFire = 200

// The wait for Firefox to be pointed at the site again has no deadline, so
// say so again every now and then rather than looking hung
const clearanceNudgeMangaFire = 1 * time.Minute

var languageNamesMangaFire = map[string]string{
  "en": "English", "ja": "Japanese", "es": "Spanish", "es-la": "Spanish (LATAM)",
  "pt-br": "Portuguese (Br)", "fr": "French", "de": "German", "it": "Italian",
  "ru": "Russian", "pl": "Polish", "ar": "Arabic", "tr": "Turkish",
  "id": "Indonesian", "th": "Thai", "vi": "Vietnamese", "zh": "Chinese",
}

func mangafire() (result DownloadResult) {
  var mangaTitle string

  defer func() {
    if r := recover(); r != nil {
      fmt.Println("\nUnexpected error:", r)
      result = downloadFailed(mangaTitle, fmt.Sprintf("Unexpected error: %v", r))
    }
  }()

  fmt.Printf("\nEnter the Manga ID or URL: ")
  var mangaInput string
  fmt.Scanf("%s", &mangaInput)

  hid := hidMangaFire(mangaInput)
  if hid == "" {
    fmt.Println("\nInvalid manga ID.")
    return downloadFailed("", "Invalid manga ID.")
  }

  client := newClientMangaFire()

  var availableLanguages []MangaFireLanguage
  err := client.retryUntilCleared(func() error {
    var attemptErr error
    mangaTitle, availableLanguages, attemptErr = getMangaDetailsMangaFire(client, hid)
    return attemptErr
  })
  if err != nil {
    fmt.Println("\n" + describeFailureMangaFire(err))
    return downloadFailed("", describeFailureMangaFire(err))
  }

  fmt.Println("")
  fmt.Println(mangaTitle)

  if len(availableLanguages) == 0 {
    fmt.Println("\nNo languages available.")
    return downloadFailed(mangaTitle, "No languages available.")
  }

  // Show available languages and let the user pick
  fmt.Println("\nAvailable languages:")
  for i, lang := range availableLanguages {
    fmt.Println(fmt.Sprintf("%d - %s (%s)", i + 1, lang.Title, lang.Code))
  }

  fmt.Printf("\nSelect language: ")
  var langInput string
  fmt.Scanf("%s", &langInput)
  langIndex, _ := strconv.Atoi(langInput)
  if langIndex < 1 || langIndex > len(availableLanguages) {
    fmt.Println("Invalid selection.")
    return downloadFailed(mangaTitle, "Invalid language selection.")
  }
  selectedLang := availableLanguages[langIndex - 1]
  langCode := strings.ToLower(selectedLang.Code)

  var chapterList []ChapterMangaFire
  err = client.retryUntilCleared(func() error {
    var attemptErr error
    chapterList, attemptErr = getChaptersMangaFire(client, hid, langCode)
    return attemptErr
  })
  if err != nil {
    fmt.Println("\nCould not get the chapter list:", describeFailureMangaFire(err))
    return downloadFailed(mangaTitle, describeFailureMangaFire(err))
  }

  if len(chapterList) == 0 {
    fmt.Println("\nNo chapters available.")
    return downloadFailed(mangaTitle, "No chapters available.")
  }

  // The api has no scanlation group names, only whether an upload is official
  // or not, and a language can carry the same chapter once per source
  sources := sourcesMangaFire(chapterList)
  showSource := false
  if len(sources) == 1 {
    fmt.Println(fmt.Sprintf("\nSource: %s (%d chapters)", sources[0].Title, sources[0].Count))
  } else {
    fmt.Println("\nAvailable sources:")
    for i, source := range sources {
      fmt.Println(fmt.Sprintf("%d - %s (%d chapters)", i + 1, source.Title, source.Count))
    }
    fmt.Println(fmt.Sprintf("%d - All (%d chapters)", len(sources) + 1, len(chapterList)))

    fmt.Printf("\nSelect source: ")
    var sourceInput string
    fmt.Scanf("%s", &sourceInput)
    sourceIndex, _ := strconv.Atoi(sourceInput)
    if sourceIndex < 1 || sourceIndex > len(sources) + 1 {
      fmt.Println("Invalid selection.")
      return downloadFailed(mangaTitle, "Invalid source selection.")
    }
    if sourceIndex <= len(sources) {
      chapterList = filterChaptersByTypeMangaFire(chapterList, sources[sourceIndex - 1].Type)
    } else {
      showSource = true
    }
  }

  fmt.Println("")
  for i, chapter := range chapterList {
    if showSource {
      fmt.Println(fmt.Sprintf("%d - %s [%s]", i + 1, chapter.ChapterTitle, chapter.ChapterType))
    } else {
      fmt.Println(fmt.Sprintf("%d - %s", i + 1, chapter.ChapterTitle))
    }
  }

  fmt.Println("\nEnter the range of chapters you want to download.")

  fmt.Printf("\nInitial chapter: ")
  var userInputFirstChapter string
  fmt.Scanf("%s", &userInputFirstChapter)
  firstChapter, _ := strconv.Atoi(userInputFirstChapter)

  fmt.Printf("\nLast chapter: ")
  var userInputLastChapter string
  fmt.Scanf("%s", &userInputLastChapter)
  lastChapter, _ := strconv.Atoi(userInputLastChapter)
  fmt.Printf("\n")

  // Use language suffix in folder name only for non-English
  langSuffix := ""
  if selectedLang.Code != "EN" {
    langSuffix = selectedLang.Code
  }

  downloaded := 0

  for i, chapter := range chapterList {
    if i >= firstChapter - 1 && i <= lastChapter - 1 {
      // A long run easily outlives the cookies, and anything else can fail
      // transiently too. Stay on this chapter until it comes down rather than
      // running down the rest of the list leaving holes behind for the user
      // to find and fetch again by hand.
      for {
        err := client.retryUntilCleared(func() error {
          return getChapterImagesMangaFire(client, mangaTitle, chapter, langSuffix)
        })
        if err == nil {
          break
        }
        fmt.Println("Could not download", chapter.ChapterTitle, "- retrying -", describeFailureMangaFire(err))
        time.Sleep(2 * time.Second)
      }
      downloaded++
    }
  }

  if downloaded == 0 {
    fmt.Printf("\nNo chapters in the selected range.\n")
    return downloadFailed(mangaTitle, "No chapters in the selected range.")
  }

  fmt.Printf("\nDownload completed!\n")

  return downloadSuccess(mangaTitle, downloaded)
}

type ChapterMangaFire struct {
  ChapterID     string  // /api/v2/chapters/{id} returns the page list
  ChapterNumber float64 // for sorting
  ChapterNumStr string  // "10.5", drives the Ch.<n> folder name
  ChapterTitle  string
  ChapterLang   string
  ChapterType   string  // "official", "unofficial" - the only source info the api has
}

type MangaFireSource struct {
  Type  string // "official"
  Title string // "Official"
  Count int
}

type MangaFireLanguage struct {
  Code  string // uppercase for display: "EN", "ES-LA"
  Title string // "English", "Spanish (LATAM)"
}

type mangaFireDetailsResponse struct {
  Data struct {
    Title     string   `json:"title"`
    Languages []string `json:"languages"` // "en", "es-la", "pt-br"
  } `json:"data"`
}

type mangaFireChaptersResponse struct {
  Data []struct {
    ID       string      `json:"id"`
    Number   json.Number `json:"number"`
    Name     string      `json:"name"`
    Language string      `json:"language"`
    Type     string      `json:"type"`
  } `json:"data"`
  Meta struct {
    LastPage int `json:"last_page"` // only sent with with_total=1
  } `json:"meta"`
}

type mangaFirePagesResponse struct {
  Data struct {
    Pages struct {
      Items []struct {
        URL string `json:"url"`
      } `json:"items"`
    } `json:"pages"`
  } `json:"data"`
}

////////////////////////////////////////////////////////////////////////////////
// request signing
////////////////////////////////////////////////////////////////////////////////

const apiPrefixMangaFire = "/api/v2"

// Every /api/ request carries a "vrf" query param: the key prefix, the current
// ten minute period in base 36, and the first 16 characters of an HMAC-SHA256
// over "<period>\n<path>?<query>". The keys are not constants - the site bakes
// new ones into its script bundle with every rebuild - see siteKeysMangaFire.
type mangaFireKeys struct {
  prefix string // "3kz", the first part of every vrf
  sign   []byte // HMAC-SHA256 key the vrf is made with
  data   []byte // AES-GCM key the x-enc response bodies are sealed with
}

func (k mangaFireKeys) ready() bool {
  return k.prefix != "" && len(k.sign) > 0 && len(k.data) > 0
}

func signMangaFire(_keys mangaFireKeys, _target string, _now time.Time) string {
  period := strconv.FormatInt(_now.Unix() / 600, 36)

  mac := hmac.New(sha256.New, _keys.sign)
  mac.Write([]byte(period + "\n" + _target))

  return fmt.Sprintf("%s.%s.%s", _keys.prefix, period, base64.URLEncoding.EncodeToString(mac.Sum(nil))[:16])
}

// The signature covers the path and query exactly as they go out, with vrf
// added last. The params are sorted only so that a url is always spelled the
// same way.
func apiRequestURLMangaFire(_baseURL string, _path string, _params [][2]string, _keys mangaFireKeys, _now time.Time) string {
  params := make([][2]string, len(_params))
  copy(params, _params)
  sort.SliceStable(params, func(i, j int) bool {
    return params[i][0] < params[j][0]
  })

  var pairs []string
  for _, param := range params {
    pairs = append(pairs, fmt.Sprintf("%s=%s", param[0], param[1]))
  }
  query := strings.Join(pairs, "&")

  target := apiPrefixMangaFire + _path
  separator := "?"
  if query != "" {
    target = fmt.Sprintf("%s?%s", target, query)
    separator = "&"
  }

  return fmt.Sprintf("%s%s%svrf=%s", _baseURL, target, separator, signMangaFire(_keys, target, _now))
}

// x-enc responses are a 12 byte nonce followed by AES-GCM over raw deflate
func decryptBodyMangaFire(_body []byte, _key []byte) ([]byte, error) {
  if len(_body) < 12 {
    return nil, fmt.Errorf("encrypted response too short (%d bytes)", len(_body))
  }

  block, err := aes.NewCipher(_key)
  if err != nil {
    return nil, err
  }
  gcm, err := cipher.NewGCM(block)
  if err != nil {
    return nil, err
  }

  sealed, err := gcm.Open(nil, _body[:12], _body[12:], nil)
  if err != nil {
    return nil, fmt.Errorf("could not decrypt the response: %v", err)
  }

  return ioutil.ReadAll(flate.NewReader(bytes.NewReader(sealed)))
}

////////////////////////////////////////////////////////////////////////////////
// http
////////////////////////////////////////////////////////////////////////////////

// mangafire.to is a single page app: every html url serves the same empty
// shell, so the title, chapter list and page urls can only come from the
// signed json api. Two routes reach it.
//
// The plain route is a cookieless request with an ordinary browser user
// agent. It goes first, and lately it is all that is needed.
//
// When Cloudflare refuses it, the connector falls back on the clearance
// Firefox already earned by browsing the site normally. The challenge cannot
// be passed from here - Cloudflare rejects the devtools protocol a headless
// browser is driven with, so even a real Chrome sits on "Just a moment..."
// forever. Two cookies are needed, not one. cf_clearance is the long lived
// proof the challenge was passed, but the site also puts Cloudflare in front
// of anything missing its own waf_pass cookie, so cf_clearance on its own
// gets a "Just a moment..." page back. waf_pass is short lived (~30 minutes)
// and Firefox is handed a new one whenever the site is opened. The clearance
// is tied to the user agent that earned it, so the cookie route sends
// Firefox's user agent while the plain route sends a generic one.
const plainUserAgentMangaFire = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

type mangaFireClient struct {
  http    *http.Client
  baseURL string

  // false: the plain route. true: Firefox's cookies travel with every request.
  useCookies bool
  clearance  string
  wafPass    string

  firefoxUserAgent string

  // Where the fallback cookies come from - Firefox's cookie db, or a stub in tests
  cookieSource func() (string, string)

  // The signing keys, read off the site the first time they are needed and
  // again whenever the api says they have been retired
  keys      mangaFireKeys
  keySource func(_withCookies bool) (mangaFireKeys, error)

  // Signatures are only good for their ten minute period; a stub in tests
  now func() time.Time
}

func newClientMangaFire() *mangaFireClient {
  client := &mangaFireClient{
    http:         &http.Client{Timeout: 60 * time.Second},
    baseURL:      baseURLMangaFire,
    cookieSource: firefoxCookiesMangaFire,
  }
  client.keySource = func(_withCookies bool) (mangaFireKeys, error) {
    return siteKeysMangaFire(client, _withCookies)
  }

  return client
}

func (c *mangaFireClient) clock() time.Time {
  if c.now != nil {
    return c.now()
  }

  return time.Now()
}

func (c *mangaFireClient) userAgent() string {
  if c.useCookies {
    return c.firefoxUserAgent
  }

  return plainUserAgentMangaFire
}

// apiGet tries the plain route and only reaches for the Firefox cookies when
// Cloudflare refuses it. Once on the cookie route a 403 means waf_pass has
// turned over (it only lasts half an hour or so, and a download easily
// outlives it), so look for fresher cookies - and failing that, check whether
// the plain route has opened back up before parking.
func (c *mangaFireClient) apiGet(_path string, _params [][2]string) ([]byte, int, error) {
  body, status, err := c.send(_path, _params, c.useCookies)
  if !isChallengedMangaFire(err) {
    return body, status, err
  }

  if !c.useCookies {
    if !c.loadFirefoxCookies() {
      return body, status, err
    }
    fmt.Println("Cloudflare refused the plain request - falling back on the Firefox cookies.")
    c.useCookies = true
    return c.send(_path, _params, true)
  }

  if c.loadFirefoxCookies() {
    fmt.Println("Picked up newer Cloudflare cookies from Firefox.")
    return c.send(_path, _params, true)
  }

  plainBody, plainStatus, plainErr := c.send(_path, _params, false)
  if isChallengedMangaFire(plainErr) {
    return body, status, err
  }
  fmt.Println("The plain route is answering again - leaving the Firefox cookies behind.")
  c.useCookies = false

  return plainBody, plainStatus, plainErr
}

// send makes one signed request on the given route. The keys are read off
// the site the first time round, and again when the api answers key_retired -
// the site rebuilds daily and every rebuild comes with new keys, so a long
// download can easily see them change under it.
func (c *mangaFireClient) send(_path string, _params [][2]string, _withCookies bool) ([]byte, int, error) {
  if !c.keys.ready() {
    if err := c.loadKeys(_withCookies); err != nil {
      return nil, 0, err
    }
  }

  body, status, err := c.get(_path, _params, _withCookies)
  if !isKeyRetiredMangaFire(err) {
    return body, status, err
  }

  fmt.Println("MangaFire has rotated its API keys - reading the new ones off the site.")
  if err := c.loadKeys(_withCookies); err != nil {
    return nil, 0, err
  }

  return c.get(_path, _params, _withCookies)
}

func (c *mangaFireClient) loadKeys(_withCookies bool) error {
  keys, err := c.keySource(_withCookies)
  if err != nil {
    return err
  }
  if !keys.ready() {
    return fmt.Errorf("the site's script bundle handed back incomplete signing keys")
  }

  c.keys = keys
  return nil
}

// loadFirefoxCookies reads the cookies back and reports whether either moved
// on. cf_clearance usually stays put for months while waf_pass turns over on
// every visit, so a change in either is worth another try. The env overrides
// only stand in for the first read - once they have gone stale the only
// place a fresh pair can come from is Firefox.
func (c *mangaFireClient) loadFirefoxCookies() bool {
  clearance, wafPass := c.cookieSource()
  if c.clearance == "" {
    if override := os.Getenv("PAPIBAQUIGRAFO_MF_CLEARANCE"); override != "" {
      clearance = override
    }
    if override := os.Getenv("PAPIBAQUIGRAFO_MF_WAF_PASS"); override != "" {
      wafPass = override
    }
  }
  if clearance == "" || wafPass == "" {
    return false
  }
  if clearance == c.clearance && wafPass == c.wafPass {
    return false
  }

  c.clearance = clearance
  c.wafPass = wafPass
  if c.firefoxUserAgent == "" {
    c.firefoxUserAgent = os.Getenv("PAPIBAQUIGRAFO_MF_UA")
    if c.firefoxUserAgent == "" {
      c.firefoxUserAgent = firefoxUserAgentMangaFire()
    }
  }

  return true
}

// waitForClearance parks until Firefox has been pointed at the site again and
// a different cookie shows up, or a minute has gone by - at which point the
// request is worth another go anyway, in case the plain route has opened back
// up. There is deliberately no deadline: giving up only moves the problem onto
// the user, who then has to work out which chapters were skipped and fetch
// them by hand. Sitting on the same chapter until a route comes back is cheaper.
func (c *mangaFireClient) waitForClearance() {
  nudge := time.Now().Add(clearanceNudgeMangaFire)
  for time.Now().Before(nudge) {
    time.Sleep(3 * time.Second)
    if c.loadFirefoxCookies() {
      fmt.Println("Picked up newer Cloudflare cookies from Firefox.")
      c.useCookies = true
      return
    }
  }

  fmt.Printf("Still waiting on %s in Firefox - trying the request again meanwhile...\n", c.baseURL)
}

// retryUntilCleared runs _attempt over and over, parking between tries, until
// it comes back with something other than a challenge. Anything that is not a
// challenge is handed straight back.
func (c *mangaFireClient) retryUntilCleared(_attempt func() error) error {
  err := _attempt()
  if !isChallengedMangaFire(err) {
    return err
  }

  fmt.Printf("\nCloudflare refused the plain request and no working Firefox cookies are at hand.\n")
  fmt.Printf("Open %s in Firefox and let the page finish loading - this picks the new cookies up on its own.\n", c.baseURL)
  fmt.Printf("Waiting - nothing is skipped, this carries on where it left off. Ctrl-C to stop.\n")

  for isChallengedMangaFire(err) {
    c.waitForClearance()
    err = _attempt()
  }

  return err
}

func (c *mangaFireClient) get(_path string, _params [][2]string, _withCookies bool) ([]byte, int, error) {
  requestURL := apiRequestURLMangaFire(c.baseURL, _path, _params, c.keys, c.clock())

  body, header, status, err := c.fetch(requestURL, _path, "application/json", _withCookies)
  if err != nil {
    return nil, status, err
  }

  if header.Get("x-enc") == "1" {
    body, err = decryptBodyMangaFire(body, c.keys.data)
    if err != nil {
      return nil, status, fmt.Errorf("%s: %v", _path, err)
    }
  }

  if !strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
    return nil, status, fmt.Errorf("unexpected non-JSON response for %s: %s", _path, truncateMangaFire(string(body), 200))
  }

  return body, status, nil
}

// fetch makes one GET on the given route and hands back the raw body. Anything
// but a 200 comes back as an *apiErrorMangaFire.
func (c *mangaFireClient) fetch(_requestURL string, _label string, _accept string, _withCookies bool) ([]byte, http.Header, int, error) {
  req, err := http.NewRequest("GET", _requestURL, nil)
  if err != nil {
    return nil, nil, 0, err
  }
  req.Header.Set("User-Agent", plainUserAgentMangaFire)
  req.Header.Set("Accept", _accept)
  req.Header.Set("Referer", fmt.Sprintf("%s/", c.baseURL))
  if _withCookies {
    // The clearance is tied to the user agent that earned it, so these two
    // have to travel together, and waf_pass has to come along or Cloudflare
    // answers with a challenge page no matter how fresh the clearance is
    req.Header.Set("User-Agent", c.firefoxUserAgent)
    req.Header.Set("Cookie", fmt.Sprintf("cf_clearance=%s; waf_pass=%s", c.clearance, c.wafPass))
  }

  resp, err := c.http.Do(req)
  if err != nil {
    return nil, nil, 0, err
  }
  defer resp.Body.Close()

  body, err := ioutil.ReadAll(resp.Body)
  if err != nil {
    return nil, resp.Header, resp.StatusCode, err
  }

  if resp.StatusCode != 200 {
    return nil, resp.Header, resp.StatusCode, newAPIErrorMangaFire(resp, _label, body)
  }

  return body, resp.Header, resp.StatusCode, nil
}

// A refused or failed request. Cloudflare's challenge and the api's own errors
// both come back as 403, and they need very different handling: only the
// first is fixed by Firefox's cookies, while a retired key is fixed by reading
// the new ones off the site.
type apiErrorMangaFire struct {
  status     int
  path       string
  body       string
  code       string // the api's own error code: "key_retired", "invalid_token", "captcha_required", ...
  message    string // the api's own message: "No query results for model [App\\Models\\Title] ..."
  challenged bool   // something only the Firefox cookies get past
}

func newAPIErrorMangaFire(_resp *http.Response, _path string, _body []byte) *apiErrorMangaFire {
  apiErr := &apiErrorMangaFire{status: _resp.StatusCode, path: _path, body: string(_body)}

  var payload struct {
    Message string `json:"message"`
    Code    string `json:"code"`
    Error   string `json:"error"`
  }
  isJSON := json.Unmarshal(_body, &payload) == nil
  if isJSON {
    apiErr.message = payload.Message
    apiErr.code = payload.Code
    if apiErr.code == "" {
      apiErr.code = payload.Error
    }
  }

  // Cloudflare's challenge is an html page, the api always answers in json.
  // captcha_required is the site's own shape picking captcha, which is what
  // waf_pass proves was solved - so Firefox's cookies are the way past it too.
  if _resp.StatusCode == 403 {
    apiErr.challenged = !isJSON || _resp.Header.Get("cf-mitigated") != "" || apiErr.code == "captcha_required"
  }

  return apiErr
}

func (e *apiErrorMangaFire) Error() string {
  return fmt.Sprintf("HTTP %d for %s: %s", e.status, e.path, truncateMangaFire(e.body, 200))
}

func asAPIErrorMangaFire(_err error) (*apiErrorMangaFire, bool) {
  var apiErr *apiErrorMangaFire
  if errors.As(_err, &apiErr) {
    return apiErr, true
  }

  return nil, false
}

func isChallengedMangaFire(_err error) bool {
  apiErr, ok := asAPIErrorMangaFire(_err)
  return ok && apiErr.challenged
}

func isKeyRetiredMangaFire(_err error) bool {
  apiErr, ok := asAPIErrorMangaFire(_err)
  return ok && apiErr.status == 403 && apiErr.code == "key_retired"
}

// The api turning down the signature itself, rather than its age, means the
// signing scheme has changed again
func isSigningBrokenMangaFire(_err error) bool {
  apiErr, ok := asAPIErrorMangaFire(_err)
  return ok && apiErr.status == 403 && (apiErr.code == "invalid_token" || apiErr.code == "missing_token")
}

// Say what went wrong instead of dumping a challenge page at the user
func describeFailureMangaFire(_err error) string {
  if isChallengedMangaFire(_err) {
    return fmt.Sprintf("Cloudflare refused the request on both routes. Open %s in Firefox, let the page load, then run this again.", baseURLMangaFire)
  }
  if isSigningBrokenMangaFire(_err) {
    return fmt.Sprintf("MangaFire turned down the request signature (%v) - the site has changed how requests are signed, and the connector needs updating.", _err)
  }

  return fmt.Sprintf("%v", _err)
}

////////////////////////////////////////////////////////////////////////////////
// signing keys
////////////////////////////////////////////////////////////////////////////////

// The home page links the site's script bundle by a hashed name that changes
// with every rebuild
var polyfillScriptRegexMangaFire = regexp.MustCompile(`https:[^"]+/polyfill-[^"]+\.js`)

const keysTimeoutMangaFire = 90 * time.Second

// The signing keys only exist inside a heavily obfuscated script bundle, which
// decrypts them at run time and hands them straight to WebCrypto. There is no
// reading them out of the source, so run the bundle and catch them on their
// way into crypto.subtle.importKey - the same trick the Keiyoushi extension
// plays in a WebView. Then ask the bundle to sign a url and keep the prefix
// off its vrf.
//
// The bundle checks it is in a browser: it salts the key its constants are
// encrypted with with navigator.appCodeName (every browser says "Mozilla",
// Deno says nothing, and the constants decode to garbage), and it wants a
// document and an XMLHttpRequest to hang its anti-devtools checks on.
const keysShimMangaFire = `
const keys = {};
const importKey = SubtleCrypto.prototype.importKey;
SubtleCrypto.prototype.importKey = function (format, key, algorithm) {
  keys[algorithm.name ?? algorithm] = Array.from(new Uint8Array(key), (b) => b.toString(16).padStart(2, '0')).join('');
  return importKey.apply(this, arguments);
};
Object.defineProperty(navigator, 'appCodeName', { value: 'Mozilla', configurable: true });
globalThis.window = globalThis;
globalThis.document = {
  querySelector: () => null,
  querySelectorAll: () => [],
  getElementById: () => null,
  addEventListener() {},
  removeEventListener() {},
};
globalThis.XMLHttpRequest = function XMLHttpRequest() {};
const site = await import(Deno.args[0]);
const sign = Object.values(site).find((value) => typeof value === 'function' && value.length === 2);
if (!sign) throw new Error('the bundle no longer exports a signing function');
const { url } = await sign({ url: location.origin + '/api/v2/me' }, (config) => config.url);
const prefix = new URL(url).searchParams.get('vrf').split('.')[0];
console.log(JSON.stringify({ prefix, sign: keys['HMAC'], data: keys['AES-GCM'] }));
Deno.exit(0);
`

// siteKeysMangaFire runs the site's bundle under Deno. Deno grants nothing by
// default, and the only permission handed out is importing modules from the
// bundle's own host - the site's code cannot touch the disk, the environment
// or the network beyond that.
func siteKeysMangaFire(_client *mangaFireClient, _withCookies bool) (mangaFireKeys, error) {
  if _, err := exec.LookPath("deno"); err != nil {
    return mangaFireKeys{}, fmt.Errorf("MangaFire now keeps its API keys inside obfuscated JavaScript, and Deno is needed to read them out. Install deno (https://deno.com) and run this again.")
  }

  home, _, _, err := _client.fetch(_client.baseURL + "/", "/", "text/html", _withCookies)
  if err != nil {
    return mangaFireKeys{}, fmt.Errorf("could not load the home page to find the signing script: %w", err)
  }

  scriptURL := polyfillScriptRegexMangaFire.FindString(string(home))
  if scriptURL == "" {
    return mangaFireKeys{}, fmt.Errorf("could not find the signing script (polyfill-*.js) on the home page - the site layout has changed")
  }
  script, err := url.Parse(scriptURL)
  if err != nil {
    return mangaFireKeys{}, fmt.Errorf("bad signing script url %q: %v", scriptURL, err)
  }

  ctx, cancel := context.WithTimeout(context.Background(), keysTimeoutMangaFire)
  defer cancel()

  cmd := exec.CommandContext(ctx, "deno", "run", "--quiet", "--no-config",
    "--location", _client.baseURL + "/",
    "--allow-import=" + script.Host,
    "-", scriptURL)
  cmd.Stdin = strings.NewReader(keysShimMangaFire)
  cmd.Env = append(os.Environ(), "NO_COLOR=1")
  var stderr bytes.Buffer
  cmd.Stderr = &stderr

  out, err := cmd.Output()
  if ctx.Err() == context.DeadlineExceeded {
    return mangaFireKeys{}, fmt.Errorf("reading the signing keys out of %s timed out", scriptURL)
  }
  if err != nil {
    return mangaFireKeys{}, fmt.Errorf("could not read the signing keys out of %s: %v: %s", scriptURL, err, truncateMangaFire(stderr.String(), 300))
  }

  return parseKeysMangaFire(out)
}

func parseKeysMangaFire(_out []byte) (mangaFireKeys, error) {
  var raw struct {
    Prefix string `json:"prefix"`
    Sign   string `json:"sign"`
    Data   string `json:"data"`
  }
  if err := json.Unmarshal(bytes.TrimSpace(_out), &raw); err != nil {
    return mangaFireKeys{}, fmt.Errorf("unexpected output from the key reader: %s", truncateMangaFire(string(_out), 200))
  }

  sign, signErr := hex.DecodeString(raw.Sign)
  data, dataErr := hex.DecodeString(raw.Data)
  if raw.Prefix == "" || signErr != nil || dataErr != nil || len(sign) != 32 || len(data) != 32 {
    return mangaFireKeys{}, fmt.Errorf("the key reader came back with unusable keys: %s", truncateMangaFire(string(_out), 200))
  }

  return mangaFireKeys{prefix: raw.Prefix, sign: sign, data: data}, nil
}

////////////////////////////////////////////////////////////////////////////////
// firefox clearance
////////////////////////////////////////////////////////////////////////////////

// The cookie db is polled while waiting on Firefox, so say this only once
var sqliteMissingWarnedMangaFire bool

// Firefox keeps its cookies in plain text inside a sqlite file. Rather than
// pull in a sqlite driver for one query, shell out to the sqlite3 binary.
// Both cookies have to come from the same profile - pairing a clearance with
// another profile's waf_pass gets the challenge page back.
func firefoxCookiesMangaFire() (string, string) {
  if _, err := exec.LookPath("sqlite3"); err != nil {
    if !sqliteMissingWarnedMangaFire {
      sqliteMissingWarnedMangaFire = true
      fmt.Println("sqlite3 is not installed, so the Firefox cookies cannot be read.")
    }
    return "", ""
  }

  home, err := os.UserHomeDir()
  if err != nil {
    return "", ""
  }

  profiles, _ := filepath.Glob(filepath.Join(home, ".mozilla", "firefox", "*", "cookies.sqlite"))
  if len(profiles) == 0 {
    return "", ""
  }

  // Newest profile first - the one being browsed with is the one with the
  // freshest cookies
  sort.Slice(profiles, func(i, j int) bool {
    return modTimeMangaFire(profiles[i]).After(modTimeMangaFire(profiles[j]))
  })

  for _, profile := range profiles {
    if clearance, wafPass := readFirefoxCookiesMangaFire(profile); clearance != "" && wafPass != "" {
      return clearance, wafPass
    }
  }

  return "", ""
}

func modTimeMangaFire(_path string) time.Time {
  info, err := os.Stat(_path)
  if err != nil {
    return time.Time{}
  }
  return info.ModTime()
}

func readFirefoxCookiesMangaFire(_cookiesPath string) (string, string) {
  // Firefox journals in wal mode and holds the newest cookies there, so the
  // sidecar has to come along or the values read back empty
  tempDir, err := ioutil.TempDir("", "papibaquigrafo")
  if err != nil {
    return "", ""
  }
  defer os.RemoveAll(tempDir)

  copyPath := filepath.Join(tempDir, "cookies.sqlite")
  if err := copyFileMangaFire(_cookiesPath, copyPath); err != nil {
    return "", ""
  }
  copyFileMangaFire(_cookiesPath + "-wal", copyPath + "-wal")

  // Oldest first so a later row for the same name overwrites an earlier one,
  // leaving the most recently used value of each
  query := "select name, value from moz_cookies where host like '%mangafire%' and name in ('cf_clearance', 'waf_pass') and value != '' order by lastAccessed asc;"
  out, err := exec.Command("sqlite3", copyPath, query).Output()
  if err != nil {
    return "", ""
  }

  var clearance, wafPass string
  for _, line := range strings.Split(string(out), "\n") {
    parts := strings.SplitN(strings.TrimSpace(line), "|", 2)
    if len(parts) != 2 {
      continue
    }

    switch parts[0] {
    case "cf_clearance":
      clearance = parts[1]
    case "waf_pass":
      wafPass = parts[1]
    }
  }

  return clearance, wafPass
}

func copyFileMangaFire(_from string, _to string) error {
  contents, err := ioutil.ReadFile(_from)
  if err != nil {
    return err
  }

  return ioutil.WriteFile(_to, contents, 0600)
}

func firefoxUserAgentMangaFire() string {
  version := "153"

  if out, err := exec.Command("firefox", "--version").Output(); err == nil {
    fields := strings.Fields(string(out))
    if len(fields) > 0 {
      major := strings.SplitN(fields[len(fields)-1], ".", 2)[0]
      if _, err := strconv.Atoi(major); err == nil {
        version = major
      }
    }
  }

  return fmt.Sprintf("Mozilla/5.0 (X11; Linux x86_64; rv:%s.0) Gecko/20100101 Firefox/%s.0", version, version)
}

////////////////////////////////////////////////////////////////////////////////
// manga
////////////////////////////////////////////////////////////////////////////////

// hidMangaFire pulls the short id out of a pasted url or a bare id. It used to
// trail the slug as "kin-no-itoo.8wz3" and now leads it as "kwyvw-nikaidou-kou",
// so handle both rather than betting on either.
func hidMangaFire(_input string) string {
  input := strings.TrimSpace(_input)
  if input == "" {
    return ""
  }

  input = strings.TrimSuffix(input, "/")
  if idx := strings.LastIndex(input, "/"); idx != -1 {
    input = input[idx + 1:]
  }
  // a pasted url can still carry a query or fragment
  if idx := strings.IndexAny(input, "?#"); idx != -1 {
    input = input[:idx]
  }

  if idx := strings.LastIndex(input, "."); idx != -1 {
    return input[idx + 1:]
  }
  if idx := strings.Index(input, "-"); idx != -1 {
    return input[:idx]
  }

  return input
}

// The title's details are also the only place the available languages are
// listed - the chapter list quietly falls back on English when it is asked
// for no language in particular
func getMangaDetailsMangaFire(_client *mangaFireClient, _hid string) (string, []MangaFireLanguage, error) {
  body, _, err := _client.apiGet(fmt.Sprintf("/titles/%s", _hid), nil)
  if err != nil {
    // A missing title and a missing route are both 404 - only call it a
    // missing title when the api says so, or the next time the api moves it
    // looks like every manga has vanished
    if apiErr, ok := asAPIErrorMangaFire(err); ok && apiErr.status == 404 && strings.Contains(apiErr.message, "No query results") {
      return "", nil, fmt.Errorf("no manga found with id %s", _hid)
    }
    return "", nil, err
  }

  var details mangaFireDetailsResponse
  if err := json.Unmarshal(body, &details); err != nil {
    return "", nil, err
  }

  title := details.Data.Title
  if title == "" {
    title = _hid
  }

  var languages []MangaFireLanguage
  seen := map[string]bool{}
  for _, code := range details.Data.Languages {
    code = strings.ToLower(strings.TrimSpace(code))
    if code != "" && !seen[code] {
      seen[code] = true
      languages = append(languages, newLanguageMangaFire(code))
    }
  }
  sort.Slice(languages, func(i, j int) bool {
    return languages[i].Code < languages[j].Code
  })

  return title, languages, nil
}

func newLanguageMangaFire(_code string) MangaFireLanguage {
  title := languageNamesMangaFire[_code]
  if title == "" {
    title = strings.ToUpper(_code)
  }

  return MangaFireLanguage{Code: strings.ToUpper(_code), Title: title}
}

////////////////////////////////////////////////////////////////////////////////
// chapters
////////////////////////////////////////////////////////////////////////////////

func getChaptersMangaFire(_client *mangaFireClient, _hid string, _lang string) ([]ChapterMangaFire, error) {
  var chapterList []ChapterMangaFire

  lastPage := 1
  for page := 1; page <= lastPage; page++ {
    if page > 1 {
      time.Sleep(500 * time.Millisecond)
    }

    // meta.last_page only comes back when with_total is asked for
    params := [][2]string{
      {"language", _lang},
      {"limit", strconv.Itoa(chapterPageSizeMangaFire)},
      {"order", "desc"},
      {"page", strconv.Itoa(page)},
      {"with_total", "1"},
    }

    body, _, err := _client.apiGet(fmt.Sprintf("/titles/%s/chapters", _hid), params)
    if err != nil {
      return nil, err
    }

    var chapters mangaFireChaptersResponse
    if err := json.Unmarshal(body, &chapters); err != nil {
      return nil, err
    }

    for _, item := range chapters.Data {
      numStr := trimChapterNumberMangaFire(item.Number.String())
      number, _ := strconv.ParseFloat(numStr, 64)

      title := fmt.Sprintf("Ch. %s", numStr)
      if item.Name != "" {
        title = fmt.Sprintf("Ch. %s - %s", numStr, item.Name)
      }

      chapterList = append(chapterList, ChapterMangaFire{
        ChapterID:     item.ID,
        ChapterNumber: number,
        ChapterNumStr: numStr,
        ChapterTitle:  title,
        ChapterLang:   strings.ToLower(item.Language),
        ChapterType:   chapterTypeMangaFire(item.Type),
      })
    }

    if page == 1 && chapters.Meta.LastPage > lastPage {
      lastPage = chapters.Meta.LastPage
    }
  }

  return sortChaptersMangaFire(chapterList), nil
}

// The api hands them back newest first
func sortChaptersMangaFire(_chapterList []ChapterMangaFire) []ChapterMangaFire {
  sort.SliceStable(_chapterList, func(i, j int) bool {
    if _chapterList[i].ChapterNumber != _chapterList[j].ChapterNumber {
      return _chapterList[i].ChapterNumber < _chapterList[j].ChapterNumber
    }
    // Same chapter from two sources: keep them in a fixed order
    return sourceLessMangaFire(_chapterList[i].ChapterType, _chapterList[j].ChapterType)
  })

  return _chapterList
}

func chapterTypeMangaFire(_type string) string {
  chapterType := strings.ToLower(strings.TrimSpace(_type))
  if chapterType == "" {
    return "unknown"
  }

  return chapterType
}

// Official first, the rest alphabetically
func sourceLessMangaFire(_a string, _b string) bool {
  if (_a == "official") != (_b == "official") {
    return _a == "official"
  }

  return _a < _b
}

func sourcesMangaFire(_chapterList []ChapterMangaFire) []MangaFireSource {
  var sources []MangaFireSource
  index := map[string]int{}

  for _, chapter := range _chapterList {
    chapterType := chapterTypeMangaFire(chapter.ChapterType)
    if i, ok := index[chapterType]; ok {
      sources[i].Count++
      continue
    }

    index[chapterType] = len(sources)
    sources = append(sources, MangaFireSource{
      Type:  chapterType,
      Title: strings.ToUpper(chapterType[:1]) + chapterType[1:],
      Count: 1,
    })
  }

  sort.Slice(sources, func(i, j int) bool {
    return sourceLessMangaFire(sources[i].Type, sources[j].Type)
  })

  return sources
}

func filterChaptersByTypeMangaFire(_chapterList []ChapterMangaFire, _type string) []ChapterMangaFire {
  var filtered []ChapterMangaFire

  for _, chapter := range _chapterList {
    if chapterTypeMangaFire(chapter.ChapterType) == _type {
      filtered = append(filtered, chapter)
    }
  }

  return filtered
}

func trimChapterNumberMangaFire(_number string) string {
  number := strings.TrimSuffix(_number, ".0")
  if number == "" {
    return "0"
  }

  return number
}

////////////////////////////////////////////////////////////////////////////////
// images
////////////////////////////////////////////////////////////////////////////////

func getChapterImagesMangaFire(_client *mangaFireClient, _mangaTitle string, _mangaChapter ChapterMangaFire, _langSuffix string) error {
  // One request returns every page - the reader itself lazy loads them, which
  // is why scraping the page only ever yielded the handful already on screen
  body, _, err := _client.apiGet(fmt.Sprintf("/chapters/%s", _mangaChapter.ChapterID), nil)
  if err != nil {
    return err
  }

  var pages mangaFirePagesResponse
  if err := json.Unmarshal(body, &pages); err != nil {
    return err
  }

  var chapterImagesList []string
  for _, page := range pages.Data.Pages.Items {
    if page.URL != "" {
      chapterImagesList = append(chapterImagesList, page.URL)
    }
  }

  if len(chapterImagesList) == 0 {
    return fmt.Errorf("no images found")
  }

  chapterFolder := fmt.Sprintf("Ch.%s", _mangaChapter.ChapterNumStr)

  fmt.Println("Downloading chapter:", chapterFolder)

  normalizedTitle := strings.ReplaceAll(_mangaTitle, ":", "-")
  var dir string
  if _langSuffix != "" {
    dir = fmt.Sprintf("%s%s/%s [%s]/%s", downloadsRoot, authorSubDir, normalizedTitle, _langSuffix, chapterFolder)
  } else {
    dir = fmt.Sprintf("%s%s/%s/%s", downloadsRoot, authorSubDir, normalizedTitle, chapterFolder)
  }
  _dir := fsCreateDir(dir, false)

  for i, chapterImageURL := range chapterImagesList {
    chapterImage := downloadImageMangaFire(_client, chapterImageURL)
    fsCreateFile(chapterImageURL, _dir, i + 1, chapterImage, false, "")
  }

  return nil
}

// The images sit on a cdn that is not behind the challenge. Retries have no
// cap - a skipped page leaves a hole in the chapter, which is worse than
// waiting for the cdn to come back
func downloadImageMangaFire(_client *mangaFireClient, _imageURL string) []byte {
  for attempt := 0; ; attempt++ {
    if attempt > 0 {
      time.Sleep(2 * time.Second)
    }

    req, err := http.NewRequest("GET", _imageURL, nil)
    if err != nil {
      fmt.Println("Error creating request:", err)
      continue
    }
    req.Header.Set("User-Agent", _client.userAgent())
    req.Header.Set("Referer", fmt.Sprintf("%s/", _client.baseURL))

    resp, err := _client.http.Do(req)
    if err != nil {
      fmt.Println("Request error. Retrying.")
      continue
    }

    res, err := ioutil.ReadAll(resp.Body)
    resp.Body.Close()
    if err != nil {
      fmt.Println("Read error. Retrying.")
      continue
    }
    if resp.StatusCode != 200 {
      fmt.Printf("HTTP %d. Retrying.\n", resp.StatusCode)
      continue
    }
    if len(res) == 0 {
      fmt.Println("Empty response. Retrying.")
      continue
    }

    return res
  }
}

func truncateMangaFire(_body string, _max int) string {
  body := strings.Join(strings.Fields(_body), " ")
  if len(body) <= _max {
    return body
  }

  return body[:_max] + "..."
}
