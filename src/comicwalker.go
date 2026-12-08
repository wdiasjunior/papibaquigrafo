package src

import (
  "bufio"
  "bytes"
  "context"
  "encoding/hex"
  "encoding/json"
  "fmt"
  "io"
  "net"
  "net/http"
  "net/url"
  "os"
  "regexp"
  "sort"
  "strconv"
  "strings"
  "time"
)

// comic-walker.com is a Next.js app on top of a public JSON API:
//   /api/contents/details/work?workCode=      title, isOneShot, the full episode list
//   /api/contents/details/episode?episodeCode=&workCode=&episodeType=
//   /api/contents/viewer?episodeId=&imageSizeType=   signed links to the pages
// No Cloudflare and no cookies, but the API answers Go's default User-Agent
// with a 403, so every request carries a browser one.
var baseURLComicWalker = "https://comic-walker.com"

const userAgentComicWalker = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

// The largest size the site's own viewer asks for (PC - mobile gets
// width:768). Any other value is a 400.
const imageSizeComicWalker = "width:1284"

// A slow transfer is fine, only one that stops delivering bytes is retried -
// same idea as weebcentral, never a total request timeout
var stallTimeoutComicWalker = 30 * time.Second

// pause between retries - tests set it to 0
var retryDelayComicWalker = 2 * time.Second

var clientComicWalker = &http.Client{
  Transport: &http.Transport{
    Proxy: http.ProxyFromEnvironment,
    DialContext: (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
    TLSHandshakeTimeout: 15 * time.Second,
    ResponseHeaderTimeout: 30 * time.Second,
  },
}

type comicWalkerEpisode struct {
  ID       string `json:"id"`
  Code     string `json:"code"`
  Title    string `json:"title"`
  IsActive bool   `json:"isActive"` // false = paywalled or out of its free window, the viewer sends no pages
  Internal struct {
    EpisodeNo int `json:"episodeNo"`
    PageCount int `json:"pageCount"`
  } `json:"internal"`
}

type comicWalkerWorkResponse struct {
  Work struct {
    Code      string `json:"code"`
    Title     string `json:"title"`
    IsOneShot bool   `json:"isOneShot"`
  } `json:"work"`
  // the whole list in reading order - latestEpisodes is the same list reversed
  FirstEpisodes struct {
    Total  int                  `json:"total"`
    Result []comicWalkerEpisode `json:"result"`
  } `json:"firstEpisodes"`
  // published volumes, some with a free trial read attached as an episode
  Comics struct {
    Result []struct {
      Episodes []comicWalkerEpisode `json:"episodes"`
    } `json:"result"`
  } `json:"comics"`
}

type comicWalkerEpisodeResponse struct {
  Episode comicWalkerEpisode `json:"episode"`
}

type comicWalkerManuscript struct {
  Page        int    `json:"page"`
  DrmMode     string `json:"drmMode"` // "xor" or "raw"
  DrmHash     string `json:"drmHash"`
  DrmImageURL string `json:"drmImageUrl"` // signed, expires about an hour after the viewer call
}

type comicWalkerViewerResponse struct {
  Manuscripts []comicWalkerManuscript `json:"manuscripts"`
}

type comicWalkerWork struct {
  Code      string
  Title     string // as the site has it - Japanese
  Folder    string // what the user picked at the folder name prompt
  IsOneShot bool
  Episodes  []comicWalkerEpisode // everything the work lists, free or not
}

type comicWalkerTarget struct {
  WorkCode    string
  EpisodeCode string // empty for a series link or a bare work code
  EpisodeType string // the episode endpoint requires one but ignores its value
}

type comicWalkerJob struct {
  Work    *comicWalkerWork
  Episode comicWalkerEpisode
}

func comicwalker() DownloadResult {
  // One reader for every prompt - a fresh one per read would buffer ahead and
  // swallow whatever the later prompts are waiting on
  input := bufio.NewReader(os.Stdin)

  fmt.Printf("\nEnter episode URL(s), a series URL, or a work code: ")
  line, _ := input.ReadString('\n')
  tokens := strings.Fields(line)

  if len(tokens) == 0 || (len(tokens) == 1 && tokens[0] == "quit") {
    return downloadCancelled()
  }

  var targets []comicWalkerTarget
  for _, token := range tokens {
    target, err := parseInputComicWalker(token)
    if err != nil {
      fmt.Println("\n" + err.Error())
      return downloadFailed("", err.Error())
    }
    targets = append(targets, target)
  }

  if len(targets) == 1 && targets[0].EpisodeCode == "" {
    return seriesComicWalker(input, targets[0].WorkCode)
  }

  for _, target := range targets {
    if target.EpisodeCode == "" {
      reason := "Paste either episode links or a single series link, not both."
      fmt.Println("\n" + reason)
      return downloadFailed("", reason)
    }
  }

  return episodesComicWalker(input, targets)
}

var detailPathComicWalker = regexp.MustCompile(`/detail/([A-Za-z0-9_]+)(?:/episodes/([A-Za-z0-9_]+))?`)
var codeComicWalker = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Takes https://comic-walker.com/detail/{work}/episodes/{episode}?episodeType=...,
// https://comic-walker.com/detail/{work}, or a bare work code like KC_000353_S
func parseInputComicWalker(_input string) (comicWalkerTarget, error) {
  input := strings.TrimSpace(_input)

  if codeComicWalker.MatchString(input) {
    return comicWalkerTarget{WorkCode: input, EpisodeType: "first"}, nil
  }

  parsed, err := url.Parse(input)
  if err != nil {
    return comicWalkerTarget{}, fmt.Errorf("Not a comic-walker link: %s", input)
  }
  match := detailPathComicWalker.FindStringSubmatch(parsed.Path)
  if match == nil {
    return comicWalkerTarget{}, fmt.Errorf("Not a comic-walker link: %s", input)
  }

  episodeType := parsed.Query().Get("episodeType")
  if episodeType == "" {
    episodeType = "first"
  }

  return comicWalkerTarget{WorkCode: match[1], EpisodeCode: match[2], EpisodeType: episodeType}, nil
}

// Every link is resolved before anything is downloaded, so a link that cannot
// be downloaded stops the run up front instead of leaving a hole halfway down
func episodesComicWalker(_input *bufio.Reader, _targets []comicWalkerTarget) DownloadResult {
  works := map[string]*comicWalkerWork{}
  var workOrder []*comicWalkerWork
  var jobs []comicWalkerJob
  var inactive []string
  seen := map[string]bool{}

  fmt.Println("")
  for _, target := range _targets {
    if seen[target.EpisodeCode] {
      continue
    }
    seen[target.EpisodeCode] = true

    work, ok := works[target.WorkCode]
    if !ok {
      fetched, err := getWorkComicWalker(target.WorkCode)
      if err != nil {
        fmt.Println("\n" + err.Error())
        return downloadFailed("", err.Error())
      }
      work = &fetched
      works[target.WorkCode] = work
      workOrder = append(workOrder, work)
    }

    episode, err := getEpisodeComicWalker(target)
    if err != nil {
      fmt.Println("\n" + err.Error())
      return downloadFailed(work.Title, err.Error())
    }

    fmt.Printf("%s - %s (%d pages)\n", work.Title, chapterFolderComicWalker(*work, episode), episode.Internal.PageCount)

    // the viewer answers these with an empty page list - permanent, not
    // something a retry gets through
    if !episode.IsActive {
      inactive = append(inactive, fmt.Sprintf("%s - %s (%s)", work.Title, episode.Title, episode.Code))
      continue
    }

    jobs = append(jobs, comicWalkerJob{Work: work, Episode: episode})
  }

  if len(inactive) > 0 {
    fmt.Println("\nNot free to read right now, so nothing was downloaded:")
    for _, episode := range inactive {
      fmt.Println("  " + episode)
    }
    return downloadFailed(workOrder[0].Title, fmt.Sprintf("%d episode(s) not free to read right now.", len(inactive)))
  }

  var folders []string
  for _, work := range workOrder {
    work.Folder = promptFolderNameComicWalker(_input, work.Title)
    folders = append(folders, work.Folder)
  }

  return downloadJobsComicWalker(jobs, strings.Join(folders, ", "))
}

func seriesComicWalker(_input *bufio.Reader, _workCode string) DownloadResult {
  work, err := getWorkComicWalker(_workCode)
  if err != nil {
    fmt.Println("\n" + err.Error())
    return downloadFailed("", err.Error())
  }

  var episodes []comicWalkerEpisode
  for _, episode := range work.Episodes {
    if episode.IsActive {
      episodes = append(episodes, episode)
    }
  }

  fmt.Println("")
  fmt.Println(work.Title)
  fmt.Println("")
  fmt.Println("Number of chapters: ", len(episodes))
  // Without this a series whose free window has passed just shows 0 chapters
  // and looks like a broken connector
  if hidden := len(work.Episodes) - len(episodes); hidden > 0 {
    fmt.Printf("Hidden: %d episodes that aren't free to read right now\n", hidden)
  }

  if len(episodes) == 0 {
    fmt.Println("\nNo chapters available.")
    return downloadFailed(work.Title, "No free chapters available.")
  }

  fmt.Println("Available chapters:")
  for i, episode := range episodes {
    fmt.Printf("%d - %s\n", i + 1, chapterFolderComicWalker(work, episode))
  }

  work.Folder = promptFolderNameComicWalker(_input, work.Title)

  fmt.Println("\nEnter the range of chapters you want to download.")

  fmt.Printf("\nInitial chapter: ")
  userInputFirstChapter, _ := _input.ReadString('\n')
  firstChapter, _ := strconv.Atoi(strings.TrimSpace(userInputFirstChapter))

  fmt.Printf("\nLast chapter: ")
  userInputLastChapter, _ := _input.ReadString('\n')
  lastChapter, _ := strconv.Atoi(strings.TrimSpace(userInputLastChapter))
  fmt.Printf("\n")

  var jobs []comicWalkerJob
  for i, episode := range episodes {
    if i >= firstChapter - 1 && i <= lastChapter - 1 {
      jobs = append(jobs, comicWalkerJob{Work: &work, Episode: episode})
    }
  }

  if len(jobs) == 0 {
    fmt.Printf("\nNo chapters in the selected range.\n")
    return downloadFailed(work.Folder, "No chapters in the selected range.")
  }

  return downloadJobsComicWalker(jobs, work.Folder)
}

func downloadJobsComicWalker(_jobs []comicWalkerJob, _resultTitle string) DownloadResult {
  fmt.Println("\nStarting Download")

  for _, job := range _jobs {
    if err := getChapterImagesComicWalker(job.Work, job.Episode); err != nil {
      fmt.Println("\n" + err.Error())
      return downloadFailed(_resultTitle, err.Error())
    }
  }

  fmt.Printf("\nDownload completed!\n")

  return downloadSuccess(_resultTitle, len(_jobs))
}

// The site only has Japanese titles, so the folder name is asked for - Enter
// keeps the site's title
func promptFolderNameComicWalker(_input *bufio.Reader, _title string) string {
  fmt.Printf("\nFolder name [%s]: ", _title)
  answer, _ := _input.ReadString('\n')

  if name := sanitizeComicWalker(answer); name != "" {
    return name
  }
  return sanitizeComicWalker(_title)
}

// Titles end up as directory names - "/" is the one character they can't carry
func sanitizeComicWalker(_name string) string {
  return strings.TrimSpace(strings.ReplaceAll(_name, "/", "-"))
}

func chapterFolderComicWalker(_work comicWalkerWork, _episode comicWalkerEpisode) string {
  // a oneshot that somehow lists several episodes keeps the regular names so
  // they don't all land in the same folder
  if _work.IsOneShot && len(_work.Episodes) <= 1 {
    return "Oneshot"
  }

  title := sanitizeComicWalker(_episode.Title)
  if title == "" {
    return fmt.Sprintf("Ch.%d", _episode.Internal.EpisodeNo)
  }
  return fmt.Sprintf("Ch.%d - %s", _episode.Internal.EpisodeNo, title)
}

func getWorkComicWalker(_workCode string) (comicWalkerWork, error) {
  params := url.Values{}
  params.Set("workCode", _workCode)

  var resp comicWalkerWorkResponse
  if err := apiGetComicWalker("/api/contents/details/work", params, &resp); err != nil {
    return comicWalkerWork{}, fmt.Errorf("Could not find work %s (%v). Episodes need the full episode link.", _workCode, err)
  }

  if resp.FirstEpisodes.Total > len(resp.FirstEpisodes.Result) {
    fmt.Printf("Warning: the site says %s has %d episodes but only listed %d.\n", _workCode, resp.FirstEpisodes.Total, len(resp.FirstEpisodes.Result))
  }

  episodes := resp.FirstEpisodes.Result
  if len(episodes) == 0 {
    // Works only readable as volume trials (KC_000353_S) have no episode list
    // of their own - their free episodes hang off the volumes instead
    for _, comic := range resp.Comics.Result {
      episodes = append(episodes, comic.Episodes...)
    }
  }

  title := sanitizeComicWalker(resp.Work.Title)
  if title == "" {
    title = _workCode
  }

  return comicWalkerWork{
    Code:      _workCode,
    Title:     title,
    IsOneShot: resp.Work.IsOneShot,
    Episodes:  episodes,
  }, nil
}

func getEpisodeComicWalker(_target comicWalkerTarget) (comicWalkerEpisode, error) {
  params := url.Values{}
  params.Set("episodeCode", _target.EpisodeCode)
  params.Set("workCode", _target.WorkCode)
  params.Set("episodeType", _target.EpisodeType)

  var resp comicWalkerEpisodeResponse
  if err := apiGetComicWalker("/api/contents/details/episode", params, &resp); err != nil {
    return comicWalkerEpisode{}, fmt.Errorf("Could not find episode %s of %s (%v).", _target.EpisodeCode, _target.WorkCode, err)
  }
  if resp.Episode.ID == "" {
    return comicWalkerEpisode{}, fmt.Errorf("No episode %s in %s.", _target.EpisodeCode, _target.WorkCode)
  }

  return resp.Episode, nil
}

// Keeps asking until the viewer hands over the page list. The only error is a
// scrambling scheme this code doesn't know - retrying can't fix that, and
// writing the pages anyway would fill the folder with noise.
func getManuscriptsComicWalker(_episode comicWalkerEpisode) ([]comicWalkerManuscript, error) {
  params := url.Values{}
  params.Set("episodeId", _episode.ID)
  params.Set("imageSizeType", imageSizeComicWalker)

  for {
    var viewer comicWalkerViewerResponse
    if err := apiGetComicWalker("/api/contents/viewer", params, &viewer); err != nil {
      fmt.Println("Could not get the page list, retrying:", err)
      time.Sleep(retryDelayComicWalker)
      continue
    }

    if len(viewer.Manuscripts) == 0 {
      fmt.Printf("No pages returned for %s, retrying - the episode may have left its free window\n", _episode.Code)
      time.Sleep(retryDelayComicWalker)
      continue
    }

    for _, manuscript := range viewer.Manuscripts {
      if _, err := decodePageComicWalker(nil, manuscript); err != nil {
        return nil, fmt.Errorf("%s page %d: %v - the site changed how it scrambles pages, the connector needs updating.", _episode.Code, manuscript.Page, err)
      }
    }

    sort.Slice(viewer.Manuscripts, func(i, j int) bool {
      return viewer.Manuscripts[i].Page < viewer.Manuscripts[j].Page
    })

    return viewer.Manuscripts, nil
  }
}

func getChapterImagesComicWalker(_work *comicWalkerWork, _episode comicWalkerEpisode) error {
  chapterFolder := chapterFolderComicWalker(*_work, _episode)

  manuscripts, err := getManuscriptsComicWalker(_episode)
  if err != nil {
    return err
  }

  fmt.Printf("Downloading chapter: %s (%d pages)\n", chapterFolder, len(manuscripts))

  dir := fmt.Sprintf("%s%s/%s/%s", downloadsRoot, authorSubDir, _work.Folder, chapterFolder)
  _dir := fsCreateDir(dir, false)

  // keep at every page until it comes down - a skipped page leaves a hole in
  // the chapter
  for i := 0; i < len(manuscripts); {
    page := manuscripts[i]

    body, status, _, err := fetchComicWalker(page.DrmImageURL)
    switch {
    case err != nil:
      fmt.Printf("Page %d: request error, retrying - %v\n", page.Page, err)
      time.Sleep(retryDelayComicWalker)
      continue
    case status == 403 || status == 410:
      // the signed links only live about an hour
      fmt.Printf("Page %d: image links expired, getting fresh ones\n", page.Page)
    case status != 200:
      fmt.Printf("Page %d: HTTP %d, retrying\n", page.Page, status)
      time.Sleep(retryDelayComicWalker)
      continue
    default:
      decoded, err := decodePageComicWalker(body, page)
      if ext := imageExtComicWalker(decoded); err == nil && ext != "" {
        fsCreateFile("page." + ext, _dir, i + 1, decoded, false, "")
        i++
        continue
      }
      fmt.Printf("Page %d did not decode to an image, getting fresh links\n", page.Page)
    }

    // only expired links and pages that didn't decode get here
    time.Sleep(retryDelayComicWalker)
    fresh, err := getManuscriptsComicWalker(_episode)
    if err != nil {
      return err
    }
    if len(fresh) != len(manuscripts) {
      // can't tell which page is which anymore - keep the old list and try
      // again rather than number pages wrong
      fmt.Printf("Page count changed from %d to %d, retrying\n", len(manuscripts), len(fresh))
      continue
    }
    manuscripts = fresh
  }

  return nil
}

// The pages come XOR-scrambled. The key is the first 16 hex chars of drmHash
// (8 bytes) repeated over the whole file - what the site's own viewer does in
// populateKey / xor. A nil _data only validates the manuscript.
func decodePageComicWalker(_data []byte, _manuscript comicWalkerManuscript) ([]byte, error) {
  switch _manuscript.DrmMode {
  case "raw":
    return _data, nil
  case "xor":
    key, err := keyComicWalker(_manuscript.DrmHash)
    if err != nil {
      return nil, err
    }
    return xorComicWalker(_data, key), nil
  default:
    return nil, fmt.Errorf("unsupported drmMode %q", _manuscript.DrmMode)
  }
}

func keyComicWalker(_drmHash string) ([]byte, error) {
  if len(_drmHash) < 16 {
    return nil, fmt.Errorf("drmHash %q is too short for a key", _drmHash)
  }
  key, err := hex.DecodeString(_drmHash[:16])
  if err != nil {
    return nil, fmt.Errorf("drmHash %q is not hex", _drmHash)
  }
  return key, nil
}

func xorComicWalker(_data []byte, _key []byte) []byte {
  out := make([]byte, len(_data))
  for i, b := range _data {
    out[i] = b ^ _key[i % len(_key)]
  }
  return out
}

// what the decoded bytes actually are - also the check that the unscrambling worked
func imageExtComicWalker(_data []byte) string {
  switch {
  case len(_data) >= 12 && string(_data[0:4]) == "RIFF" && string(_data[8:12]) == "WEBP":
    return "webp"
  case len(_data) >= 3 && _data[0] == 0xFF && _data[1] == 0xD8 && _data[2] == 0xFF:
    return "jpg"
  case len(_data) >= 8 && string(_data[0:8]) == "\x89PNG\r\n\x1a\n":
    return "png"
  }
  return ""
}

// Errors only for 400/404 - a bad code or link, which no retry fixes and which
// only comes up while resolving what the user typed. Everything else (network,
// stalls, 403, 429, 5xx, a body that doesn't parse) is retried until it goes
// through.
func apiGetComicWalker(_path string, _params url.Values, _out interface{}) error {
  apiURL := fmt.Sprintf("%s%s?%s", baseURLComicWalker, _path, _params.Encode())
  rateLimitWait := 5 * time.Second

  for {
    body, status, header, err := fetchComicWalker(apiURL)
    if err != nil {
      fmt.Println("Request error, retrying:", apiURL, "-", err)
      time.Sleep(retryDelayComicWalker)
      continue
    }

    switch {
    case status == 200:
      if err := json.Unmarshal(body, _out); err != nil {
        fmt.Println("Could not parse response, retrying:", apiURL, "-", err)
        time.Sleep(retryDelayComicWalker)
        continue
      }
      return nil
    case status == 400 || status == 404:
      return fmt.Errorf("HTTP %d", status)
    case status == 429:
      wait := rateLimitWait
      if retryAfter, err := strconv.Atoi(header.Get("Retry-After")); err == nil {
        wait = time.Duration(retryAfter) * time.Second
      }
      fmt.Println("Rate limited, waiting", wait)
      time.Sleep(wait)
      if rateLimitWait < 60 * time.Second {
        rateLimitWait *= 2
      }
    default:
      fmt.Println("Request error, retrying:", apiURL, "- status", status)
      time.Sleep(retryDelayComicWalker)
    }
  }
}

// One attempt. A slow body is fine as long as bytes keep arriving; the
// watchdog cancels the request only after stallTimeoutComicWalker of silence.
func fetchComicWalker(_url string) ([]byte, int, http.Header, error) {
  ctx, cancel := context.WithCancel(context.Background())
  defer cancel()

  req, err := http.NewRequestWithContext(ctx, "GET", _url, nil)
  if err != nil {
    return nil, 0, nil, err
  }
  req.Header.Set("User-Agent", userAgentComicWalker)
  req.Header.Set("Referer", baseURLComicWalker + "/")

  resp, err := clientComicWalker.Do(req)
  if err != nil {
    return nil, 0, nil, err
  }
  defer resp.Body.Close()

  watchdog := time.AfterFunc(stallTimeoutComicWalker, cancel)
  defer watchdog.Stop()

  var buf bytes.Buffer
  chunk := make([]byte, 32 * 1024)
  for {
    n, err := resp.Body.Read(chunk)
    if n > 0 {
      watchdog.Reset(stallTimeoutComicWalker)
      buf.Write(chunk[:n])
    }
    if err == io.EOF {
      break
    }
    if err != nil {
      return nil, resp.StatusCode, resp.Header, fmt.Errorf("transfer stalled: %w", err)
    }
  }

  return buf.Bytes(), resp.StatusCode, resp.Header, nil
}
