package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Story struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	By        string    `json:"by"`
	Source    string    `json:"source"`
	Points    int       `json:"points"`
	Comments  int       `json:"comments"`
	Published time.Time `json:"published"`
	Summary   string    `json:"summary"`
}

type Feed struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}
type Store struct {
	// Version records which format library.json is in, so a one-time
	// conversion such as migrateSaved runs once and never again.
	Version int             `json:"version"`
	Feeds   []Feed          `json:"feeds"`
	Saved   map[string]bool `json:"saved"`
	// OfferedDefaults lists the URLs of default sources this library has
	// already been given, so a new default is added once and a default the
	// reader removed doesn't come back.
	OfferedDefaults []string `json:"offeredDefaults"`
}

// storeVersion is the current library.json format. Version 1 changed feed
// story IDs from "feed-<feed name>-<link>" to "feed-<link>".
const storeVersion = 1

type App struct {
	mu     sync.Mutex
	store  Store
	path   string
	client *http.Client
}

// defaults are the sources a new library starts with. Existing libraries get
// any default they haven't been offered yet the next time the app starts, so
// add new ones to the end.
var defaults = []Feed{
	{Name: "Hacker News", URL: "https://news.ycombinator.com/"},
	{Name: "The Verge", URL: "https://www.theverge.com/rss/index.xml"},
	{Name: "Ars Technica", URL: "https://feeds.arstechnica.com/arstechnica/index"},
	{Name: "GitHub Blog", URL: "https://github.blog/feed/"},
	{Name: "BleepingComputer", URL: "https://www.bleepingcomputer.com/feed/"},
	{Name: "404 Media", URL: "https://www.404media.co/rss/"},
}

// originalDefaults is how many of defaults existed before libraries recorded
// OfferedDefaults. A library without that record is treated as having been
// offered these.
//
// One-time exception: a library created by the release that first added
// BleepingComputer started with all five defaults but has no record either.
// It can't be told apart from an older library upgraded by that release,
// which never got BleepingComputer, so if its reader removed
// BleepingComputer, it comes back once. From then on it is recorded and
// stays removed.
const originalDefaults = 4

func main() {
	dataDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	if override := os.Getenv("TLDR_DATA_DIR"); override != "" {
		dataDir = override
	} else {
		dataDir = filepath.Join(dataDir, "tldr")
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		log.Fatal(err)
	}
	a := &App{path: filepath.Join(dataDir, "library.json"), client: &http.Client{Timeout: 12 * time.Second}}
	a.load()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", a.home)
	mux.HandleFunc("GET /api/stories", a.stories)
	mux.HandleFunc("GET /api/feeds", a.getFeeds)
	mux.HandleFunc("POST /api/feeds", a.addFeed)
	mux.HandleFunc("PUT /api/feeds", a.updateFeed)
	mux.HandleFunc("DELETE /api/feeds", a.deleteFeed)
	mux.HandleFunc("POST /api/saved", a.toggleSaved)
	mux.HandleFunc("GET /api/saved", a.getSaved)
	port := "8537"
	if override := os.Getenv("TLDR_PORT"); override != "" {
		n, err := strconv.Atoi(override)
		if err != nil || n < 1 || n > 65535 {
			log.Fatalf("TLDR_PORT must be a number from 1 to 65535, got %q", override)
		}
		port = override
	}
	addr := "127.0.0.1:" + port
	log.Printf("TLDR is ready at http://%s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func (a *App) load() {
	b, err := os.ReadFile(a.path)
	loaded := err == nil && json.Unmarshal(b, &a.store) == nil
	if a.store.Feeds == nil {
		a.store.Feeds = append([]Feed{}, defaults...)
	}
	if a.store.Saved == nil {
		a.store.Saved = map[string]bool{}
	}
	if !loaded {
		// A new library already uses the current format and has every
		// default. (An unreadable file is left alone until the next change,
		// as before.)
		a.store.Version = storeVersion
		for _, d := range defaults {
			a.store.OfferedDefaults = append(a.store.OfferedDefaults, d.URL)
		}
		return
	}
	changed := false
	if a.store.Version < 1 {
		a.store.Saved = migrateSaved(a.store.Saved, a.store.Feeds)
		a.store.Version = storeVersion
		changed = true
	}
	if a.store.OfferedDefaults == nil {
		for _, d := range defaults[:originalDefaults] {
			a.store.OfferedDefaults = append(a.store.OfferedDefaults, d.URL)
		}
		changed = true
	}
	if a.addNewDefaults() {
		changed = true
	}
	if changed {
		if err := a.persist(); err != nil {
			log.Printf("could not save updated library: %v", err)
		}
	}
}

// addNewDefaults adds each default source the library hasn't been offered
// yet, unless a source with that URL is already there, and records it as
// offered. It reports whether anything changed.
func (a *App) addNewDefaults() bool {
	changed := false
	for _, d := range defaults {
		if slices.Contains(a.store.OfferedDefaults, d.URL) {
			continue
		}
		if !slices.ContainsFunc(a.store.Feeds, func(f Feed) bool { return f.URL == d.URL }) {
			a.store.Feeds = append(a.store.Feeds, d)
			log.Printf("added new default source %s", d.Name)
		}
		a.store.OfferedDefaults = append(a.store.OfferedDefaults, d.URL)
		changed = true
	}
	return changed
}

// migrateSaved converts bookmarks from the old feed story ID format,
// "feed-<feed name>-<link>", to "feed-<link>". The old IDs broke when a feed
// was renamed, and two feeds with the same name shared IDs. It only runs on
// libraries older than version 1, so every "feed-" ID it sees is old.
func migrateSaved(saved map[string]bool, feeds []Feed) map[string]bool {
	// Try the longest names first, so a feed named "A-B" wins over "A".
	names := make([]string, 0, len(feeds))
	for _, f := range feeds {
		names = append(names, f.Name)
	}
	slices.SortFunc(names, func(x, y string) int { return len(y) - len(x) })
	out := make(map[string]bool, len(saved))
	for id, v := range saved {
		if rest, ok := strings.CutPrefix(id, "feed-"); ok {
			id = "feed-" + oldLink(rest, names)
		}
		out[id] = out[id] || v
	}
	return out
}

// oldLink returns the article link from the "<feed name>-<link>" part of an
// old ID. Names can contain "-" and can even be URLs, so a current feed name
// is matched first. An ID that is already just a link (saved by a build that
// used the new IDs but didn't record a version yet) is kept. For a feed that
// has since been removed, it falls back to the first "-" followed by an
// article URL. Anything else is returned unchanged rather than cut down.
func oldLink(rest string, names []string) string {
	for _, n := range names {
		if link, ok := strings.CutPrefix(rest, n+"-"); ok && validArticleURL(link) {
			return link
		}
	}
	if validArticleURL(rest) {
		return rest
	}
	for s := rest; ; {
		i := strings.Index(s, "-")
		if i < 0 {
			return rest
		}
		if s = s[i+1:]; validArticleURL(s) {
			return s
		}
	}
}

func (a *App) persist() error {
	b, err := json.MarshalIndent(a.store, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.path, b, 0600)
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}

func (a *App) getFeeds(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	writeJSON(w, a.store.Feeds)
}

func (a *App) addFeed(w http.ResponseWriter, r *http.Request) {
	var f Feed
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
		http.Error(w, "Invalid feed", 400)
		return
	}
	f.URL = strings.TrimSpace(f.URL)
	f.Name = strings.TrimSpace(f.Name)
	u, err := url.ParseRequestURI(f.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		http.Error(w, "Enter a valid http or https feed URL", 400)
		return
	}
	if f.Name == "" {
		f.Name = u.Hostname()
	}
	if f, err = a.resolveFeed(f); err != nil {
		http.Error(w, "Could not read that feed: "+err.Error(), 400)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, old := range a.store.Feeds {
		if old.URL == f.URL {
			http.Error(w, "Feed already added", 409)
			return
		}
	}
	a.store.Feeds = append(a.store.Feeds, f)
	if err := a.persist(); err != nil {
		http.Error(w, "Could not save feed", 500)
		return
	}
	writeJSON(w, f)
}

// updateFeed renames a feed and/or points it at a new URL. The feed to change
// is chosen by its current URL in the query string; the body holds the new
// name and URL.
func (a *App) updateFeed(w http.ResponseWriter, r *http.Request) {
	oldURL := r.URL.Query().Get("url")
	var f Feed
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
		http.Error(w, "Invalid feed", 400)
		return
	}
	f.URL = strings.TrimSpace(f.URL)
	f.Name = strings.TrimSpace(f.Name)
	u, err := url.ParseRequestURI(f.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		http.Error(w, "Enter a valid http or https feed URL", 400)
		return
	}
	if f.Name == "" {
		f.Name = u.Hostname()
	}
	if f.URL != oldURL {
		if f, err = a.resolveFeed(f); err != nil {
			http.Error(w, "Could not read that feed: "+err.Error(), 400)
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := -1
	for i, old := range a.store.Feeds {
		if old.URL == oldURL {
			idx = i
		} else if old.URL == f.URL {
			http.Error(w, "Feed already added", 409)
			return
		}
	}
	if idx < 0 {
		http.Error(w, "Feed not found", 404)
		return
	}
	prev := a.store.Feeds[idx]
	a.store.Feeds[idx] = f
	if err := a.persist(); err != nil {
		a.store.Feeds[idx] = prev
		http.Error(w, "Could not save changes", 500)
		return
	}
	writeJSON(w, f)
}

func (a *App) deleteFeed(w http.ResponseWriter, r *http.Request) {
	feedURL := r.URL.Query().Get("url")
	a.mu.Lock()
	defer a.mu.Unlock()
	filtered := make([]Feed, 0, len(a.store.Feeds))
	for _, f := range a.store.Feeds {
		if f.URL != feedURL {
			filtered = append(filtered, f)
		}
	}
	a.store.Feeds = filtered
	if err := a.persist(); err != nil {
		http.Error(w, "Could not save changes", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) toggleSaved(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.store.Saved[id] {
		delete(a.store.Saved, id)
	} else {
		a.store.Saved[id] = true
	}
	if err := a.persist(); err != nil {
		http.Error(w, "Could not save article", 500)
		return
	}
	writeJSON(w, map[string]bool{"saved": a.store.Saved[id]})
}

func (a *App) getSaved(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	writeJSON(w, a.store.Saved)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) stories(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	feeds := append([]Feed(nil), a.store.Feeds...)
	saved := a.store.Saved
	a.mu.Unlock()
	wanted := r.URL.Query().Get("source")
	all := make([]Story, 0, 100)
	type result struct {
		feed    int
		stories []Story
	}
	results := make(chan result, len(feeds))
	var wg sync.WaitGroup
	for i, f := range feeds {
		if wanted != "all" && wanted != "" && fmt.Sprint(i) != wanted {
			continue
		}
		wg.Add(1)
		go func(i int, f Feed) {
			defer wg.Done()
			stories, err := a.fetchFeed(f)
			if err == nil {
				results <- result{feed: i, stories: stories}
			}
		}(i, f)
	}
	go func() { wg.Wait(); close(results) }()
	byFeed := make([][]Story, len(feeds))
	for result := range results {
		byFeed[result.feed] = result.stories
	}
	for _, s := range byFeed {
		all = append(all, s...)
	}
	if wanted == "saved" {
		all = all[:0]
		// Saved IDs are resolved from current feeds; an unavailable item stays safely bookmarked.
		for _, f := range feeds {
			if s, e := a.fetchFeed(f); e == nil {
				all = append(all, s...)
			}
		}
		filtered := all[:0]
		for _, s := range all {
			if saved[s.ID] {
				filtered = append(filtered, s)
			}
		}
		all = filtered
	}
	// Story IDs come from the article link, so the same article in two feeds
	// has one ID. Show it once, from the source listed first in the sidebar.
	seen := map[string]bool{}
	all = slices.DeleteFunc(all, func(s Story) bool {
		dup := seen[s.ID]
		seen[s.ID] = true
		return dup
	})
	for i := range all {
		all[i].Summary = plain(all[i].Summary)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Published.After(all[j].Published) })
	writeJSON(w, all)
}

// A Fetcher knows how to read one kind of source, such as RSS and Atom feeds
// or a site's API. To support a new kind, implement Fetcher and add it to
// fetchers.
type Fetcher interface {
	// Handles reports whether this fetcher reads the feed at u.
	Handles(u *url.URL) bool
	// Resolve checks f before it is saved and returns the feed to save. It
	// may change f.URL, for example to the feed a website's home page
	// advertises.
	Resolve(a *App, f Feed) (Feed, error)
	// Fetch loads f's current stories. Each story's Source should be f.Name,
	// since the reader may have renamed the feed.
	Fetch(a *App, f Feed) ([]Story, error)
}

// fetchers are checked in order and the first that handles a feed's URL reads
// it. rssFeed handles every URL, so it must stay last.
var fetchers = []Fetcher{hackerNews{}, rssFeed{}}

// fetcherFor returns the Fetcher that reads the feed at feedURL.
func fetcherFor(feedURL string) Fetcher {
	u, err := url.Parse(feedURL)
	if err != nil {
		u = &url.URL{} // only a catch-all like rssFeed will claim it
	}
	for _, fe := range fetchers {
		if fe.Handles(u) {
			return fe
		}
	}
	panic("no fetcher handles " + feedURL + "; rssFeed must be last in fetchers")
}

// fetchFeed loads a feed's current stories.
func (a *App) fetchFeed(f Feed) ([]Story, error) {
	return fetcherFor(f.URL).Fetch(a, f)
}

// resolveFeed checks a feed before it is saved; see Fetcher.Resolve.
func (a *App) resolveFeed(f Feed) (Feed, error) {
	return fetcherFor(f.URL).Resolve(a, f)
}

// hackerNews reads the Hacker News front page through its API, because the
// RSS feed has no points, comment counts or authors.
type hackerNews struct{}

// Handles matches only the front page. Other Hacker News URLs, such as
// news.ycombinator.com/rss, are read as RSS: story IDs differ between the two
// ("feed-<link>" for RSS, "hn-<id>" for the API), so moving an existing RSS
// subscription to the API would orphan its bookmarks.
func (hackerNews) Handles(u *url.URL) bool {
	return u.Hostname() == "news.ycombinator.com" && (u.Path == "" || u.Path == "/")
}

// Resolve checks that the API returns stories. Every Hacker News URL reads
// the same front page, so f is saved as given.
func (h hackerNews) Resolve(a *App, f Feed) (Feed, error) {
	stories, err := h.Fetch(a, f)
	if err == nil && len(stories) == 0 {
		err = errors.New("no stories found there")
	}
	return f, err
}

type hnItem struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	By          string `json:"by"`
	Score       int    `json:"score"`
	Descendants int    `json:"descendants"`
	Time        int64  `json:"time"`
}

func (hackerNews) Fetch(a *App, f Feed) ([]Story, error) {
	var ids []int
	if err := a.fetchJSON("https://hacker-news.firebaseio.com/v0/topstories.json?print=pretty", &ids); err != nil {
		return nil, err
	}
	if len(ids) > 30 {
		ids = ids[:30]
	}
	sem := make(chan struct{}, 8)
	out := make(chan Story, len(ids))
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var item hnItem
			if a.fetchJSON(fmt.Sprintf("https://hacker-news.firebaseio.com/v0/item/%d.json", id), &item) == nil {
				link := item.URL
				if link == "" {
					link = fmt.Sprintf("https://news.ycombinator.com/item?id=%d", id)
				}
				out <- Story{ID: fmt.Sprintf("hn-%d", id), Title: item.Title, URL: link, By: item.By, Source: f.Name, Points: item.Score, Comments: item.Descendants, Published: time.Unix(item.Time, 0)}
			}
		}(id)
	}
	go func() { wg.Wait(); close(out) }()
	items := make([]Story, 0, len(ids))
	for s := range out {
		items = append(items, s)
	}
	return items, nil
}

var blocks = regexp.MustCompile(`(?is)<(item|entry)\b[^>]*>(.*?)</(item|entry)\s*>`)
var tags = regexp.MustCompile(`(?is)<[^>]*>`)
var cdata = regexp.MustCompile(`(?is)<!\[CDATA\[(.*?)\]\]>`)
var linkTag = regexp.MustCompile(`(?is)<link\b([^>]*)>`)
var hrefAttr = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
var relAttr = regexp.MustCompile(`(?i)rel\s*=\s*["']([^"']+)["']`)

// htmlAttrs matches name=value attributes in an HTML tag. HTML allows values
// in double quotes, single quotes, or no quotes at all.
var htmlAttrs = regexp.MustCompile(`(?is)(?:^|\s)([\w:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)

func value(block, name string) string {
	re := regexp.MustCompile(`(?is)<(?:[\w.-]+:)?` + name + `\b[^>]*>(.*?)</(?:[\w.-]+:)?` + name + `\s*>`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return ""
	}
	return html.UnescapeString(strings.TrimSpace(m[1]))
}

// rssFeed reads RSS and Atom feeds. It handles every URL, so it is the
// fallback for sources no other Fetcher claims.
type rssFeed struct{}

func (rssFeed) Handles(*url.URL) bool { return true }

// Resolve checks that f.URL has stories. A website's home page loads fine but
// has no stories, so when given one it follows the page's
// <link rel="alternate"> feed link instead of saving an empty source.
func (rssFeed) Resolve(a *App, f Feed) (Feed, error) {
	b, final, err := a.fetchPage(f.URL)
	if err != nil {
		return f, err
	}
	if len(parseFeed(f, b)) > 0 {
		return f, nil
	}
	// Relative links are resolved against the page's address after any
	// redirects, as a browser would.
	if alt := feedLink(b, final); alt != "" && alt != f.URL {
		if b, _, err := a.fetchPage(alt); err == nil && len(parseFeed(f, b)) > 0 {
			f.URL = alt
			return f, nil
		}
	}
	return f, errors.New("no stories found there. Check that it is an RSS or Atom feed URL")
}

// feedLink returns the absolute URL of the first RSS or Atom feed an HTML
// page advertises, or "" if it has none.
func feedLink(page []byte, base string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	for _, m := range linkTag.FindAllStringSubmatch(string(page), -1) {
		attrs := map[string]string{}
		for _, am := range htmlAttrs.FindAllStringSubmatch(m[1], -1) {
			if name := strings.ToLower(am[1]); attrs[name] == "" {
				attrs[name] = html.UnescapeString(am[2] + am[3] + am[4])
			}
		}
		if !slices.Contains(strings.Fields(strings.ToLower(attrs["rel"])), "alternate") || attrs["href"] == "" {
			continue
		}
		// The type may carry parameters, as in "application/rss+xml; charset=UTF-8".
		if t, _, err := mime.ParseMediaType(attrs["type"]); err != nil || (t != "application/rss+xml" && t != "application/atom+xml") {
			continue
		}
		u, err := b.Parse(strings.TrimSpace(attrs["href"]))
		if err == nil && validArticleURL(u.String()) {
			return u.String()
		}
	}
	return ""
}

func (rssFeed) Fetch(a *App, f Feed) ([]Story, error) {
	b, _, err := a.fetchPage(f.URL)
	if err != nil {
		return nil, err
	}
	return parseFeed(f, b), nil
}

// fetchPage downloads target and also returns the URL it ended up at after
// redirects.
func (a *App) fetchPage(target string) ([]byte, string, error) {
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "TLDR Reader/1.0 (+local personal reader)")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", errors.New(resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	return b, resp.Request.URL.String(), err
}

func parseFeed(f Feed, b []byte) []Story {
	var out []Story
	for _, m := range blocks.FindAllStringSubmatch(string(b), -1) {
		block, kind := m[2], strings.ToLower(m[1])
		title, link, id := value(block, "title"), value(block, "link"), value(block, "guid")
		author, published, summary := value(block, "creator"), value(block, "pubDate"), value(block, "description")
		if author == "" {
			author = value(block, "author")
		}
		if kind == "entry" {
			if v := value(block, "updated"); v != "" {
				published = v
			}
			if summary == "" {
				summary = value(block, "summary")
			}
			if summary == "" {
				summary = value(block, "content")
			}
			for _, lm := range linkTag.FindAllStringSubmatch(block, -1) {
				attrs := lm[1]
				hm := hrefAttr.FindStringSubmatch(attrs)
				if len(hm) > 1 {
					link = hm[1]
					rm := relAttr.FindStringSubmatch(attrs)
					if len(rm) < 2 || rm[1] == "alternate" {
						break
					}
				}
			}
			id = value(block, "id")
		}
		if link == "" {
			link = id
		}
		if !validArticleURL(link) {
			continue
		}
		key := link
		if key == "" {
			key = title
		}
		pub, _ := parseTime(published)
		// The ID is the article link alone, so bookmarks don't depend on
		// the feed's name or URL, which the reader can change.
		out = append(out, Story{ID: "feed-" + key, Title: plain(title), URL: link, By: plain(author), Source: f.Name, Summary: plain(summary), Published: pub})
	}
	for i := range out {
		if out[i].Published.IsZero() {
			out[i].Published = time.Now().Add(-time.Duration(i) * time.Minute)
		}
	}
	return out
}

func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, time.RFC3339, time.RFC3339Nano, "Mon, 02 Jan 2006 15:04:05 -0700"} {
		if t, e := time.Parse(layout, s); e == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("unknown date")
}
func (a *App) fetchJSON(target string, dst any) error {
	r, e := a.client.Get(target)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return errors.New(r.Status)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(dst)
}

func plain(s string) string {
	s = cdata.ReplaceAllString(s, "$1")
	return strings.TrimSpace(strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(s, " "))), " "))
}

func validArticleURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}
