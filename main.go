package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const version = "0.5.3"

var apiClient = &http.Client{Timeout: 30 * time.Second}
var downloadClient = &http.Client{}
var appBaseDir = "."

type apiResponse[T any] struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    T      `json:"data"`
}

type videoInfo struct {
	BVID     string `json:"bvid"`
	Aid      int64  `json:"aid"`
	Title    string `json:"title"`
	Duration int    `json:"duration"`
	Pages    []page `json:"pages"`
}

type page struct {
	CID      int64  `json:"cid"`
	Page     int    `json:"page"`
	Part     string `json:"part"`
	Duration int    `json:"duration"`
}

type playData struct {
	Quality           int      `json:"quality"`
	Format            string   `json:"format"`
	AcceptQuality     []int    `json:"accept_quality"`
	AcceptDescription []string `json:"accept_description"`
	DURL              []durl   `json:"durl"`
	SupportFormats    []struct {
		Quality        int    `json:"quality"`
		NewDescription string `json:"new_description"`
		DisplayDesc    string `json:"display_desc"`
	} `json:"support_formats"`
	Dash *struct {
		Video []dashStream `json:"video"`
		Audio []dashStream `json:"audio"`
	} `json:"dash"`
}

type dashStream struct {
	ID        int    `json:"id"`
	BaseURL   string `json:"baseUrl"`
	BaseURL2  string `json:"base_url"`
	Bandwidth int64  `json:"bandwidth"`
	Codecs    string `json:"codecs"`
	Codecid   int      `json:"codecid"`
	Width     int      `json:"width"`
	Height    int      `json:"height"`
	BackupURL []string `json:"backupUrl"`
	BackupURL2 []string `json:"backup_url"`
}

func (s dashStream) mediaURL() string {
	if s.BaseURL != "" {
		return s.BaseURL
	}
	return s.BaseURL2
}

func (s dashStream) allURLs() []string {
	var urls []string
	if s.BaseURL != "" {
		urls = append(urls, s.BaseURL)
	}
	if s.BaseURL2 != "" && s.BaseURL2 != s.BaseURL {
		urls = append(urls, s.BaseURL2)
	}
	urls = append(urls, s.BackupURL...)
	urls = append(urls, s.BackupURL2...)
	return urls
}

type durl struct {
	Size      int64    `json:"size"`
	URL       string   `json:"url"`
	BackupURL []string `json:"backup_url"`
}

type downloadInput struct {
	BVID, Title, Part, Cookie, Output, After, Mode string
	CID, Aid, SourceFolder, TargetFolder           int64
	QN, Duration, PageNumber, PageCount            int
}

type task struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	Downloaded int64          `json:"downloaded"`
	Total      int64          `json:"total"`
	Error      string         `json:"error,omitempty"`
	PostAction string         `json:"post_action,omitempty"`
	Playable   bool           `json:"playable"`
	CanRetry   bool           `json:"can_retry,omitempty"`
	Path       string         `json:"-"`
	Created    int64          `json:"created"`
	Duration   int            `json:"duration,omitempty"`
	PartInfo   string         `json:"part_info,omitempty"`
	MediaType  string         `json:"media_type,omitempty"`
	input      *downloadInput `json:"-"`
}

var tasks = struct {
	sync.RWMutex
	m map[string]*task
}{m: make(map[string]*task)}

var downloadSlots = make(chan struct{}, 2)

func main() {
	if executable, err := os.Executable(); err == nil {
		appBaseDir = filepath.Dir(executable)
	}
	listen := flag.String("listen", "127.0.0.1:17890", "本地界面监听地址")
	noOpen := flag.Bool("no-open", false, "不自动打开浏览器")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("/", serveUI)
	mux.HandleFunc("/api/info", handleInfo)
	mux.HandleFunc("/api/download", handleDownload)
	mux.HandleFunc("/api/tasks", handleTasks)
	mux.HandleFunc("/api/tasks/retry", handleTaskRetry)
	mux.HandleFunc("/api/tasks/retry-failed", handleTaskRetryFailed)
	mux.HandleFunc("/api/tasks/clear", handleTaskClear)
	mux.HandleFunc("/api/favorites/history", handleMigrationHistory)
	mux.HandleFunc("/api/favorites/undo", handleUndoMigration)
	mux.HandleFunc("/api/session", handleSession)
	mux.HandleFunc("/api/feed", handleFeed)
	mux.HandleFunc("/api/search", handleSearch)
	mux.HandleFunc("/api/favorites", handleFavorites)
	mux.HandleFunc("/api/favorite/items", handleFavoriteItems)
	mux.HandleFunc("/api/qr/start", handleQRStart)
	mux.HandleFunc("/api/qr/poll", handleQRPoll)
	mux.HandleFunc("/api/image", handleImage)
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"name": "BiliGreen", "version": version})
	})
	mux.HandleFunc("/api/qualities", handleQualities)
	mux.HandleFunc("/api/audio-qualities", handleAudioQualities)
	mux.HandleFunc("/api/media", handleMedia)
	mux.HandleFunc("/api/settings", handleSettings)
	mux.HandleFunc("/api/open-folder", handleOpenFolder)

	server := &http.Server{Addr: *listen, Handler: localOnly(mux), ReadHeaderTimeout: 5 * time.Second}
	mux.HandleFunc("/api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
		go func() {
			time.Sleep(150 * time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		}()
	})
	pageURL := "http://" + *listen
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		if existingInstance(pageURL) {
			_ = openBrowser(pageURL)
			return
		}
		message := "BiliGreen 启动失败：" + err.Error()
		writeStartupError(message)
		fmt.Fprintln(os.Stderr, message)
		return
	}
	if !*noOpen {
		go func() { time.Sleep(350 * time.Millisecond); _ = openBrowser(pageURL) }()
	}
	fmt.Printf("BiliGreen %s 已启动：%s\n按 Ctrl+C 退出。\n", version, pageURL)
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "启动失败：", err)
		writeStartupError("BiliGreen 运行失败：" + err.Error())
	}
}

func existingInstance(pageURL string) bool {
	probe := &http.Client{Timeout: 1200 * time.Millisecond}
	resp, err := probe.Get(pageURL + "/api/version")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var result struct {
		Name string `json:"name"`
	}
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result) == nil && result.Name == "BiliGreen"
}

func writeStartupError(message string) {
	path := filepath.Join(appBaseDir, "BiliGreen-startup-error.txt")
	if err := os.WriteFile(path, []byte(message+"\n"), 0644); err != nil {
		_ = os.WriteFile(filepath.Join(os.TempDir(), "BiliGreen-startup-error.txt"), []byte(message+"\n"), 0644)
	}
}

func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.RemoteAddr
		if !strings.HasPrefix(host, "127.0.0.1:") && !strings.HasPrefix(host, "[::1]:") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func biliErrorMessage(code int, msg string) string {
	if code == 87008 || msg == "87008" {
		return "87008（该视频为UP主充电/包月专属视频，需开通专属充电后才可观看或下载）"
	}
	if msg != "" {
		return msg
	}
	return strconv.Itoa(code)
}

func handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in struct{ URL, Cookie string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		jsonError(w, 400, "请求格式错误")
		return
	}
	bvid, err := extractBVID(in.URL)
	if err != nil {
		jsonError(w, 400, err.Error())
		return
	}
	if in.Cookie == "" {
		in.Cookie = currentCookie()
	}
	var out apiResponse[videoInfo]
	if err := getJSON(r.Context(), "https://api.bilibili.com/x/web-interface/view?bvid="+url.QueryEscape(bvid), in.Cookie, &out); err != nil {
		jsonError(w, 502, err.Error())
		return
	}
	if out.Code != 0 {
		jsonError(w, 502, "B站返回："+out.Message)
		return
	}
	writeJSON(w, out.Data)
}

func handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var in downloadInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		jsonError(w, 400, "请求格式错误")
		return
	}
	if in.BVID == "" || in.CID == 0 {
		jsonError(w, 400, "缺少视频信息")
		return
	}
	if in.QN == 0 && in.Mode != "audio" {
		in.QN = 80
	}
	if in.Output == "" {
		in.Output = defaultDownloadDir()
	}
	in.Output = expandOutputPath(in.Output)
	if !filepath.IsAbs(in.Output) {
		in.Output = filepath.Join(appBaseDir, in.Output)
	}
	id := strconv.FormatInt(time.Now().UnixNano(), 36)
	name := safeName(in.Title)
	if in.PageCount > 1 {
		if in.Part != "" && in.Part != in.Title {
			name += fmt.Sprintf(" - P%d.%s", in.PageNumber, safeName(in.Part))
		} else {
			name += fmt.Sprintf(" - P%d", in.PageNumber)
		}
	} else if in.Part != "" && in.Part != in.Title {
		name += " - " + safeName(in.Part)
	}
	name += " [" + in.BVID + "]"
	ext := ".mp4"
	if in.Mode == "audio" {
		ext = ".m4a"
	}
	partInfo := ""
	if in.PageCount > 1 {
		partInfo = fmt.Sprintf("P%d/%d · %s", in.PageNumber, in.PageCount, in.Part)
	}
	t := &task{
		ID:        id,
		Name:      name + ext,
		Status:    "排队中",
		Created:   time.Now().UnixNano(),
		Duration:  in.Duration,
		PartInfo:  partInfo,
		MediaType: in.Mode,
		input:     &in,
	}
	tasks.Lock()
	tasks.m[id] = t
	snapshot := *t
	tasks.Unlock()

	go runDownloadTask(t, &in)
	writeJSON(w, snapshot)
}

func runDownloadTask(t *task, in *downloadInput) {
	downloadSlots <- struct{}{}
	defer func() { <-downloadSlots }()
	cookie := in.Cookie
	if cookie == "" {
		cookie = currentCookie()
	}
	if in.Aid == 0 && in.After != "" && in.SourceFolder != 0 && in.BVID != "" {
		var viewOut apiResponse[videoInfo]
		if err := getJSON(context.Background(), "https://api.bilibili.com/x/web-interface/view?bvid="+url.QueryEscape(in.BVID), cookie, &viewOut); err == nil && viewOut.Data.Aid != 0 {
			in.Aid = viewOut.Data.Aid
		}
	}
	setTask(t, func(t *task) { t.Status = "正在获取下载地址" })
	if in.Mode == "audio" {
		if err := downloadAudio(context.Background(), t, in.BVID, in.CID, in.QN, cookie, in.Output); err != nil {
			failTask(t, err)
			return
		}
		if in.After != "" && in.Aid != 0 && in.SourceFolder != 0 {
			finishFavoriteAction(context.Background(), t, cookie, in.After, in.SourceFolder, in.TargetFolder, in.Aid, in.BVID, in.Title)
		}
	} else {
		downloadTask(context.Background(), t, in.BVID, in.CID, in.Aid, in.QN, cookie, in.Output, in.After, in.SourceFolder, in.TargetFolder, in.Title)
	}
}

// Both retry paths claim the failure under tasks.Lock before dispatching a worker.
// A stale page must not be able to queue another copy of a running or completed task.
func claimRetryLocked(t *task) bool {
	if t.input == nil || (t.Status != "失败" && t.Error == "") {
		return false
	}
	t.Status = "排队重试中"
	t.Error = ""
	t.CanRetry = false
	return true
}

func handleTaskRetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		var in struct{ ID string `json:"id"` }
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
		id = in.ID
	}
	tasks.Lock()
	t, ok := tasks.m[id]
	if !ok || t.input == nil {
		tasks.Unlock()
		jsonError(w, 404, "任务不存在或缺少重试信息")
		return
	}
	if !claimRetryLocked(t) {
		tasks.Unlock()
		jsonError(w, http.StatusConflict, "任务已不在失败状态，请刷新队列")
		return
	}
	in := *t.input
	snapshot := *t
	tasks.Unlock()

	go runDownloadTask(t, &in)
	writeJSON(w, map[string]any{"ok": true, "task": snapshot})
}

func handleTaskRetryFailed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	tasks.Lock()
	var toRetry []*task
	for _, t := range tasks.m {
		if claimRetryLocked(t) {
			toRetry = append(toRetry, t)
		}
	}
	tasks.Unlock()

	for _, t := range toRetry {
		go runDownloadTask(t, t.input)
	}
	writeJSON(w, map[string]any{"ok": true, "retried_count": len(toRetry)})
}

func handleTaskClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	filter := r.URL.Query().Get("type")
	tasks.Lock()
	defer tasks.Unlock()
	for id, t := range tasks.m {
		if filter == "failed" {
			if t.Status == "失败" || t.Error != "" {
				delete(tasks.m, id)
			}
		} else if filter == "completed" {
			if strings.HasPrefix(t.Status, "完成") {
				delete(tasks.m, id)
			}
		} else {
			if strings.HasPrefix(t.Status, "完成") || t.Status == "失败" {
				delete(tasks.m, id)
			}
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

func handleTasks(w http.ResponseWriter, r *http.Request) {
	tasks.RLock()
	defer tasks.RUnlock()
	list := make([]task, 0, len(tasks.m))
	for _, t := range tasks.m {
		list = append(list, *t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created > list[j].Created })
	writeJSON(w, list)
}

func downloadTask(ctx context.Context, t *task, bvid string, cid, aid int64, qn int, cookie, output, after string, sourceFolder, targetFolder int64, title string) {
	if aid == 0 && after != "" && sourceFolder != 0 && bvid != "" {
		var viewOut apiResponse[videoInfo]
		if err := getJSON(ctx, "https://api.bilibili.com/x/web-interface/view?bvid="+url.QueryEscape(bvid), cookie, &viewOut); err == nil && viewOut.Data.Aid != 0 {
			aid = viewOut.Data.Aid
		}
	}
	setTask(t, func(t *task) { t.Status = "正在获取下载地址" })
	endpoint := fmt.Sprintf("https://api.bilibili.com/x/player/playurl?bvid=%s&cid=%d&qn=%d&fnval=0&fourk=1", url.QueryEscape(bvid), cid, qn)
	var out apiResponse[playData]
	if err := getJSON(ctx, endpoint, cookie, &out); err != nil {
		failTask(t, err)
		return
	}
	if out.Code != 0 {
		failTask(t, fmt.Errorf("B站返回：%s", biliErrorMessage(out.Code, out.Message)))
		return
	}
	if len(out.Data.DURL) == 0 || out.Data.Quality != qn || qn > 80 {
		if err := downloadDASH(ctx, t, bvid, cid, qn, cookie, output); err != nil {
			failTask(t, err)
			return
		}
		if after != "" && aid != 0 && sourceFolder != 0 {
			finishFavoriteAction(ctx, t, cookie, after, sourceFolder, targetFolder, aid, bvid, title)
		}
		return
	}
	if len(out.Data.DURL) > 1 {
		failTask(t, errors.New("该视频由多个媒体片段组成，当前版本暂不支持无损拼接"))
		return
	}
	media := out.Data.DURL[0]
	setTask(t, func(t *task) {
		t.Total = media.Size
		t.Status = fmt.Sprintf("下载中（实际清晰度 %d）", out.Data.Quality)
	})
	if err := os.MkdirAll(output, 0755); err != nil {
		failTask(t, err)
		return
	}
	finalPath := filepath.Join(output, t.Name)
	partPath := finalPath + ".part"
	if err := downloadFile(ctx, media.URL, partPath, cookie, t); err != nil {
		failTask(t, err)
		return
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		failTask(t, err)
		return
	}
	setTask(t, func(t *task) { t.Path = finalPath; t.Playable = true })
	if after != "" && aid != 0 && sourceFolder != 0 {
		finishFavoriteAction(ctx, t, cookie, after, sourceFolder, targetFolder, aid, bvid, title)
	} else {
		setTask(t, func(t *task) { t.Status = "完成" })
	}
}

func downloadStream(ctx context.Context, stream dashStream, path, cookie string, t *task) error {
	urls := stream.allURLs()
	if len(urls) == 0 {
		return errors.New("缺少有效下载地址")
	}
	var lastErr error
	for idx, u := range urls {
		if u == "" {
			continue
		}
		if idx > 0 {
			if f, err := os.OpenFile(path, os.O_TRUNC|os.O_WRONLY, 0644); err == nil {
				_ = f.Close()
			}
			setTask(t, func(t *task) { t.Downloaded = 0 })
		}
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt) * time.Second):
				}
			}
			lastErr = singleDownloadFile(ctx, u, path, cookie, t)
			if lastErr == nil {
				return nil
			}
			if errors.Is(lastErr, context.Canceled) {
				return lastErr
			}
		}
	}
	return lastErr
}

func downloadFile(ctx context.Context, mediaURL, path, cookie string, t *task) error {
	return downloadStream(ctx, dashStream{BaseURL: mediaURL}, path, cookie, t)
}

func singleDownloadFile(ctx context.Context, mediaURL, path, cookie string, t *task) error {
	var offset int64
	if st, err := os.Stat(path); err == nil {
		offset = st.Size()
	}
	setTask(t, func(t *task) { t.Downloaded = offset })
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	setHeaders(req, cookie)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		if offset > 0 {
			_ = f.Truncate(0)
			_, _ = f.Seek(0, io.SeekStart)
			offset = 0
			reqFull, _ := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
			setHeaders(reqFull, cookie)
			respFull, errFull := downloadClient.Do(reqFull)
			if errFull == nil {
				defer respFull.Body.Close()
				if respFull.StatusCode == http.StatusOK {
					resp = respFull
					goto READ_BODY
				}
			}
		}
		return fmt.Errorf("媒体服务器返回 %s", resp.Status)
	}
	if offset > 0 && resp.StatusCode == http.StatusOK {
		offset = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
		_, _ = f.Seek(0, io.SeekStart)
	}
READ_BODY:
	buf := make([]byte, 256*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			offset += int64(n)
			now := offset
			setTask(t, func(t *task) { t.Downloaded = now })
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

func getJSON(ctx context.Context, endpoint, cookie string, dst any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	setHeaders(req, cookie)
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("B站接口返回 %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst)
}

func setHeaders(req *http.Request, cookie string) {
	req.Header.Set("User-Agent", "Mozilla/5.0 BiliGreen/"+version)
	req.Header.Set("Referer", "https://www.bilibili.com/")
	if strings.TrimSpace(cookie) != "" {
		req.Header.Set("Cookie", strings.TrimSpace(cookie))
	}
}

func extractBVID(s string) (string, error) {
	s = strings.TrimSpace(s)
	for _, field := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '?' || r == '&' || r == '=' || r == ' ' }) {
		if len(field) >= 12 && strings.EqualFold(field[:2], "BV") {
			return field[:12], nil
		}
	}
	if len(s) == 12 && strings.EqualFold(s[:2], "BV") {
		return s, nil
	}
	return "", errors.New("请输入包含 BV 号的视频链接（暂不支持短链接和 av 号）")
}

func safeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "bilibili-video"
	}
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	s = r.Replace(s)
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120])
	}
	return s
}

func setTask(t *task, fn func(*task)) { tasks.Lock(); defer tasks.Unlock(); fn(t) }
func failTask(t *task, err error) {
	setTask(t, func(t *task) {
		t.Status = "失败"
		t.Error = err.Error()
		t.CanRetry = (t.input != nil)
	})
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
func jsonError(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	writeJSON(w, map[string]string{"error": msg})
}

func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}
