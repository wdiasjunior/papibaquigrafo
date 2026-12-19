package src

import (
  "fmt"
  "errors"
  "io/ioutil"
  "net/http"
  "encoding/json"
  "sort"
  "strconv"
  "strings"
  "bufio"
  "os"
  "time"
)

func mangadex() DownloadResult {
  fmt.Printf("\nEnter the Manga ID: ")
  var userInput string
  fmt.Scanf("%s", &userInput)

  mangaInfo, err := getMangaMangadex(userInput)
  if err != nil {
    fmt.Println(err)
    return downloadFailed("", err.Error())
  }
  if mangaInfo.Result != "ok" {
    fmt.Println(mangaInfo.Result)
    return downloadFailed("", mangaInfo.Result)
  }

  mangaChapters, err := getMangaChaptersMangadex(mangaInfo)
  if err != nil {
    fmt.Println(err)
    return downloadFailed("", err.Error())
  }
  if len(mangaChapters.Data) == 0 {
    fmt.Println("No chapters available\n")
    // return
  }
  var mangaTitle string
  if mangaInfo.Data.Attributes.Title.EN != "" {
    mangaTitle = mangaInfo.Data.Attributes.Title.EN
  } else if mangaInfo.Data.Attributes.Title.JARomaji != "" {
    mangaTitle = mangaInfo.Data.Attributes.Title.JARomaji
  } else if mangaInfo.Data.Attributes.Title.JA != "" {
    mangaTitle = mangaInfo.Data.Attributes.Title.JA
  } else {
    mangaTitle = "manga - unknown title"
  }
  fmt.Println("")
  fmt.Println(mangaTitle)
  fmt.Println("")
  fmt.Println("Number of chapters: ", len(mangaChapters.Data))
  // Without this an all-external title (MANGA Plus, K MANGA...) just shows 0
  // chapters and looks like a broken connector
  if hidden := countExternalChaptersMangadex(mangaInfo.Data.ID); hidden > 0 {
    fmt.Printf("Hidden: %d chapters that only link to official sites (MANGA Plus, Manga UP!, K MANGA, ...)\n", hidden)
  }
  fmt.Println("Available chapters:")

  var arr []string
  if len(mangaChapters.Data) == 1 && mangaChapters.Data[0].Attributes.Chapter == nil {
    fmt.Println("Oneshot")
  } else {
    for _, chapter := range mangaChapters.Data {
      if chapter.Attributes.Chapter != nil {
        arr = append(arr, *chapter.Attributes.Chapter)
      }
    }

    for _, i := range arr {
      fmt.Println(i)
    }
  }

  fmt.Println("\nEnter the chapters you want to download\n")
  fmt.Println("Options: 'all', 'asf (all chapters in a single folder)', 'range', 'chapter numbers separated by spaces', 'oneshot', 'covers', 'quit'\n")
  // One reader for the whole prompt - a fresh one per read would buffer ahead
  // and swallow whatever the range prompts are waiting on
  _input := bufio.NewReader(os.Stdin)
  cancelled := false
  // Only the range option knows how many chapters it picked
  selectedChapters := 0
  loop: for {
    fmt.Printf("-> ")
    userInput, _ := _input.ReadString('\n')
    userInput = strings.TrimSuffix(userInput, "\n")

    // The download path indexes the first chapter unconditionally, so an empty
    // list must stop here. Covers are still hosted on MangaDex, so they stay available
    if len(mangaChapters.Data) == 0 && userInput != "covers" && userInput != "quit" {
      fmt.Println("\nNo chapters to download.")
      return downloadFailed(mangaTitle, "No downloadable chapters")
    }

    switch userInput {
      case "all":
        getMangaChapterImagesMangadex(mangaTitle, mangaChapters, "", false)
        break loop
      case "asf":
        getMangaChapterImagesMangadex(mangaTitle, mangaChapters, "", true)
        break loop
      case "range":
        rangeChapters, err := selectChapterRangeMangadex(_input, mangaChapters)
        if err != nil {
          fmt.Println("\n" + err.Error())
          return downloadFailed(mangaTitle, err.Error())
        }
        selectedChapters = len(rangeChapters.Data)
        getMangaChapterImagesMangadex(mangaTitle, rangeChapters, "", false)
        break loop
      case "oneshot":
        getMangaChapterImagesMangadex(mangaTitle, mangaChapters, "oneshot", true)
        break loop
      case "covers":
        getMangaCoversMangadex(mangaTitle, mangaInfo.Data.ID)
        break loop
      case "quit":
        cancelled = true
        break loop
      default:
        getMangaChapterImagesMangadex(mangaTitle, mangaChapters, userInput, false)
    }
    break loop
  }

  if cancelled {
    return downloadCancelled()
  }

  fmt.Printf("\nDownload completed!\n")

  // Mangadex downloads every selected chapter inside one call, so outside of a
  // range there is no per chapter count to report here
  return downloadSuccess(mangaTitle, selectedChapters)
}

// The listing prints chapter numbers instead of positions, so the range is read
// as chapter numbers too - the same values the "chapter numbers" option takes.
// Decimals such as 10.5 are part of the numbering here, hence the float parse.
func selectChapterRangeMangadex(_input *bufio.Reader, _mangaChapters MangaChaptersMangadex) (MangaChaptersMangadex, error) {
  fmt.Println("\nEnter the range of chapters you want to download.")

  fmt.Printf("\nInitial chapter: ")
  userInputFirstChapter, _ := _input.ReadString('\n')
  firstChapter, err := strconv.ParseFloat(strings.TrimSpace(userInputFirstChapter), 64)
  if err != nil {
    return MangaChaptersMangadex{}, errors.New("Invalid initial chapter.")
  }

  fmt.Printf("\nLast chapter: ")
  userInputLastChapter, _ := _input.ReadString('\n')
  lastChapter, err := strconv.ParseFloat(strings.TrimSpace(userInputLastChapter), 64)
  if err != nil {
    return MangaChaptersMangadex{}, errors.New("Invalid last chapter.")
  }

  if lastChapter < firstChapter {
    firstChapter, lastChapter = lastChapter, firstChapter
  }

  // Same struct minus the chapters outside the range, so the download path can
  // treat it as if it were the whole feed
  rangeChapters := _mangaChapters
  rangeChapters.Data = nil
  for _, chapter := range _mangaChapters.Data {
    // Chapters with no number - oneshots and the like - cannot be placed in a
    // range, so they are left to the 'oneshot' option
    if chapter.Attributes.Chapter == nil {
      continue
    }
    chapterNumber, err := strconv.ParseFloat(*chapter.Attributes.Chapter, 64)
    if err != nil {
      continue
    }
    if chapterNumber >= firstChapter && chapterNumber <= lastChapter {
      rangeChapters.Data = append(rangeChapters.Data, chapter)
    }
  }
  rangeChapters.Total = len(rangeChapters.Data)

  if len(rangeChapters.Data) == 0 {
    return MangaChaptersMangadex{}, errors.New("No chapters in the selected range.")
  }

  fmt.Printf("\n")

  return rangeChapters, nil
}

type MangaDataMangadex struct {
  Result string `json:"result"`
  Data struct {
    ID string `json:"id"`
    Attributes struct {
      Title struct {
        EN string `json:"en"`
        JARomaji string `json:"ja-ro"`
        JA string `json:"ja"`
      } `json:"title"`
      AvailableTranslatedLanguages []string `json:"availableTranslatedLanguages"`
    } `json:"attributes"`
  } `json:"data"`
}

func getMangaMangadex(_mangaId string) (MangaDataMangadex, error) {
  var url string = fmt.Sprintf("https://api.mangadex.org/manga/%s", _mangaId)
  var mangaData MangaDataMangadex

  resp, err := http.Get(url)
  if err != nil {
    return mangaData, errors.New("Could not get manga info")
  }
  defer resp.Body.Close()
  body, err := ioutil.ReadAll(resp.Body)
  if err != nil {
    return mangaData, errors.New("Could not parse body")
  }
  if err := json.Unmarshal(body, &mangaData); err != nil {
    fmt.Println("Could not unmarshal JSON")
    return mangaData, errors.New("Could not unmarshal JSON")
  }
  return mangaData, nil
}

type MangaCoversDataMangadex struct {
  Result string `json:"result"`
  Data []struct {
    Attributes struct {
      Volume string `json:"volume"`
      FileName string `json:"fileName"`
      Locale string `json:"locale"`
    } `json:"attributes"`
  } `json:"data"`
  Total int `json:"total"`
}

// One page of the cover list, retried until it comes back. Only ja and en are
// requested: on titles with many scanlation covers the other languages used to
// fill the whole first page and push the wanted ones past it.
func getMangaCoversPageMangadex(_mangaId string, _limit int, _offset int) MangaCoversDataMangadex {
  var url string = fmt.Sprintf("https://api.mangadex.org/cover?limit=%d&offset=%d&manga[]=%s&locales[]=ja&locales[]=en&order[volume]=asc", _limit, _offset, _mangaId)
  for {
    var page MangaCoversDataMangadex
    resp, err := http.Get(url)
    if err != nil {
      fmt.Println("Request error. Retrying.")
      time.Sleep(time.Second)
      continue
    }
    body, err := ioutil.ReadAll(resp.Body)
    resp.Body.Close()
    if err != nil || resp.StatusCode != http.StatusOK {
      fmt.Println("Request error. Retrying.")
      time.Sleep(time.Second)
      continue
    }
    if err := json.Unmarshal(body, &page); err != nil {
      fmt.Println("Could not unmarshal JSON. Retrying.")
      time.Sleep(time.Second)
      continue
    }
    return page
  }
}

func getMangaCoversMangadex(_mangaTitle string, _mangaId string) {
  // TODO
  // - automate saving covers in the first chapter of their respective volume
  // 100 is the most /cover hands out per request
  var _limit = 100
  mangaCoversData := getMangaCoversPageMangadex(_mangaId, _limit, 0)
  // Keep paging until the offset passes Total - a single page silently dropped
  // every cover past the first 100
  for offset := _limit; offset < mangaCoversData.Total; offset += _limit {
    page := getMangaCoversPageMangadex(_mangaId, _limit, offset)
    // A stale Total must not keep this spinning on empty pages
    if len(page.Data) == 0 {
      break
    }
    mangaCoversData.Data = append(mangaCoversData.Data, page.Data...)
  }

  var dir string = fmt.Sprintf("%s%s/%s", downloadsRoot, authorSubDir, _mangaTitle)
  _dir := fsCreateDir(dir, true)
  for _, cover := range mangaCoversData.Data {
    // skip covers that are not en or jp
    if cover.Attributes.Locale == "ja" || cover.Attributes.Locale == "en" {
      var url string = fmt.Sprintf("https://uploads.mangadex.org/covers/%s/%s", _mangaId, cover.Attributes.FileName)
      var coverImage []byte
      for {
        resp, err := http.Get(url)
        if err != nil {
          fmt.Println("Request error. Retrying.")
          time.Sleep(time.Second)
          continue
        }
        res, err := ioutil.ReadAll(resp.Body)
        resp.Body.Close()
        // A 429 or 5xx body is an error page, not the cover - never save it
        if err != nil || resp.StatusCode != http.StatusOK {
          fmt.Println("Request error. Retrying.")
          time.Sleep(time.Second)
          continue
        }
        coverImage = res
        break
      }

      var coverFileName = fmt.Sprintf("Cover %s - %s", cover.Attributes.Volume, cover.Attributes.Locale)
      fsCreateFile(cover.Attributes.FileName, _dir, 0, coverImage, true, coverFileName)
    }
  }
}

type MangaChaptersMangadex struct {
  Result string `json:"result"`
  Data []struct {
    ID string `json:"id"`
    Attributes struct {
      Chapter *string `json:"chapter"`
      Title *string `json:"title"`
    } `json:"attributes"`
  } `json:"data"`
  Total int `json:"total"`
}

var languageMangadex string = "en"

// One page of the manga feed. The feed comes back in no particular order, so
// every page has to be fetched before the list is sorted - a partial fetch is a
// random subset of the chapters, not the first N of them.
//
// includeExternalUrl: 0 = only chapters hosted on MangaDex, 1 = ONLY the ones
// that link out to an official reader (MANGA Plus, Manga UP!, K MANGA, Comikey...),
// omitted = both. External chapters have 0 pages or a single placeholder image,
// never the real chapter, so downloads must always use 0.
func getMangaChaptersPageMangadex(_mangaId string, _limit int, _offset int, _language string, _includeExternalUrl int) (MangaChaptersMangadex, error) {
  var url string = fmt.Sprintf("https://api.mangadex.org/manga/%s/feed?includeFuturePublishAt=0&includeExternalUrl=%d&limit=%d&offset=%d&contentRating[]=safe&contentRating[]=suggestive&contentRating[]=erotica&contentRating[]=pornographic&translatedLanguage[]=%s", _mangaId, _includeExternalUrl, _limit, _offset, _language)
  var page MangaChaptersMangadex

  resp, err := http.Get(url)
  if err != nil {
    return page, errors.New("Could not get manga chapters")
  }
  body, err := ioutil.ReadAll(resp.Body)
  resp.Body.Close()
  if err != nil {
    return page, errors.New("Could not parse body")
  }
  if err := json.Unmarshal(body, &page); err != nil {
    fmt.Println("Could not unmarshal JSON")
    return page, errors.New("Could not unmarshal JSON")
  }
  return page, nil
}

func getMangaChaptersMangadex(_mangaInfo MangaDataMangadex) (MangaChaptersMangadex, error) {
  var queryLimit int = 500

  mangaChapters, err := getMangaChaptersPageMangadex(_mangaInfo.Data.ID, queryLimit, 0, languageMangadex, 0)
  if err != nil {
    return mangaChapters, err
  }

  // Total is the real chapter count, so keep paging until the offset passes it.
  // The old loop stopped after the second page, which silently dropped every
  // chapter past 1000 on long running titles.
  for offset := queryLimit; offset < mangaChapters.Total; offset += queryLimit {
    page, err := getMangaChaptersPageMangadex(_mangaInfo.Data.ID, queryLimit, offset, languageMangadex, 0)
    if err != nil {
      return mangaChapters, err
    }
    // A stale Total must not keep this spinning on empty pages
    if len(page.Data) == 0 {
      break
    }
    mangaChapters.Data = append(mangaChapters.Data, page.Data...)
  }

  sort.Slice(mangaChapters.Data, func(i, j int) bool {
    var chapterA, chapterB string

    if mangaChapters.Data[i].Attributes.Chapter != nil {
      chapterA = *mangaChapters.Data[i].Attributes.Chapter
    }
    if mangaChapters.Data[j].Attributes.Chapter != nil {
      chapterB = *mangaChapters.Data[j].Attributes.Chapter
    }

    numA, _ := strconv.ParseFloat(chapterA, 64)
    numB, _ := strconv.ParseFloat(chapterB, 64)

    return numA < numB
  })

  return mangaChapters, nil
}

// How many chapters the feed hides because they only link to an official site.
// limit=0 still returns the total. This only feeds a message, so a failed
// lookup counts as 0 instead of stopping the run.
func countExternalChaptersMangadex(_mangaId string) int {
  page, err := getMangaChaptersPageMangadex(_mangaId, 0, 0, languageMangadex, 1)
  if err != nil {
    return 0
  }
  return page.Total
}

type MangaImagesMangadex struct {
  Result string `json:"result"`
  Chapter struct {
    Hash string `json:"hash"`
    Data []string `json:"data"`
  } `json:"chapter"`
}

func getMangaChapterImagesMangadex(_mangaTitle string, _mangaChapters MangaChaptersMangadex, _userInput string, _singleFolder bool) {
  fmt.Println("\nStarting Download")

  userInput := strings.Split(_userInput, " ")

  // In single folder mode every chapter lands in the same directory, so the
  // page number has to keep counting across chapters - restarting at 1 makes
  // each chapter overwrite the previous one
  var pageOffset int = 0

  var i int = 0
  i: for {
    var chapterNameNoNIL string
    if _userInput == "oneshot" {
      chapterNameNoNIL = "Oneshot"
    } else if _mangaChapters.Data[i].Attributes.Chapter == nil {
      chapterNameNoNIL = ""
    } else {
      chapterNameNoNIL = *_mangaChapters.Data[i].Attributes.Chapter
    }
    if (contains(userInput, chapterNameNoNIL, _userInput == "oneshot")) || (_userInput == "oneshot") || (_userInput == "") {
      var url string = fmt.Sprintf("https://api.mangadex.org/at-home/server/%s", _mangaChapters.Data[i].ID)
      var mangaChapterImages MangaImagesMangadex

      for {
        resp, err := http.Get(url)
        if err != nil {
          fmt.Println("Request error. Retrying.")
          continue
        }
        defer resp.Body.Close()
        body, err := ioutil.ReadAll(resp.Body)
        if err != nil {
          fmt.Println("Request error. Retrying.")
        }
        if err := json.Unmarshal(body, &mangaChapterImages); err != nil {
          fmt.Println("Could not unmarshal JSON - manga chapter images")
        } else {
          break
        }
      }

      if len(mangaChapterImages.Chapter.Data) > 0 {
        // TODO - if "all" option, and name == nil then it is probably a oneshot. fix empty chapter number and set it to 0?
        var dir string
        if _singleFolder {
          dir = fmt.Sprintf("%s%s/%s", downloadsRoot, authorSubDir, _mangaTitle)
        } else if _userInput == "oneshot" {
          dir = fmt.Sprintf("%s%s/%s/Oneshot", downloadsRoot, authorSubDir, _mangaTitle)
        } else {
          if _mangaChapters.Data[i].Attributes.Title != nil && len(*_mangaChapters.Data[i].Attributes.Title) > 0 {
            dir = fmt.Sprintf("%s%s/%s/Ch.%s - %s", downloadsRoot, authorSubDir, _mangaTitle, chapterNameNoNIL, *_mangaChapters.Data[i].Attributes.Title)
          } else {
            dir = fmt.Sprintf("%s%s/%s/Ch.%s", downloadsRoot, authorSubDir, _mangaTitle, chapterNameNoNIL)
          }
        }
        fmt.Println("Downloading chapter: ", chapterNameNoNIL)
        _dir := fsCreateDir(dir, _singleFolder)
        var j int = 0
        j: for {
          var url string = fmt.Sprintf("https://uploads.mangadex.org/data/%s/%s", mangaChapterImages.Chapter.Hash, mangaChapterImages.Chapter.Data[j])
          var chapterImage []byte
          for {
            resp, err := http.Get(url)
            if err != nil {
              fmt.Println("Request error. Retrying.")
              continue
            }
            defer resp.Body.Close()
            res, err := ioutil.ReadAll(resp.Body)
            if err != nil {
              fmt.Println("Request error. Retrying.")
            } else {
              chapterImage = res
              break
            }
          }

          fsCreateFile(mangaChapterImages.Chapter.Data[j], _dir, pageOffset + j + 1, chapterImage, false, "")
          if j < len(mangaChapterImages.Chapter.Data) - 1 {
            j++
          } else {
            break j
          }
        }
        if _singleFolder {
          pageOffset += len(mangaChapterImages.Chapter.Data)
        }
      }
    }
    if i < len(_mangaChapters.Data) - 1 {
      i++
    } else {
      break i
    }
  }
}
