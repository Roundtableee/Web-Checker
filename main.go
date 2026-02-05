package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/xuri/excelize/v2"
)

type Job struct {
	Name string
	URL  string
}

type Result struct {
	Name       string
	URL        string
	Status     string
	StatusCode int
	Elapsed    time.Duration
}

func main() {
	inPath := flag.String("in", "list.xlsx", "")
	outPath := flag.String("out", "result.xlsx", "")
	workers := flag.Int("workers", 10, "")
	timeoutSec := flag.Int("timeout", 5, "")
	allowInsecure := flag.Bool("insecure", false, "")
	flag.Parse()

	if *workers <= 0 {
		*workers = 10
	}
	if *timeoutSec <= 0 {
		*timeoutSec = 5
	}
	if _, err := os.Stat(*inPath); err != nil {
		fmt.Println("input file not found:", *inPath)
		os.Exit(1)
	}

	jobs, err := readJobs(*inPath)
	if err != nil {
		fmt.Println("read input error:", err)
		os.Exit(1)
	}
	if len(jobs) == 0 {
		fmt.Println("no rows found in input")
		os.Exit(1)
	}

	client := newHTTPClient(time.Duration(*timeoutSec)*time.Second, *allowInsecure)

	jobCh := make(chan Job)
	resCh := make(chan Result)

	var wg sync.WaitGroup
	wg.Add(*workers)
	for i := 0; i < *workers; i++ {
		go func() {
			defer wg.Done()
			for j := range jobCh {
				resCh <- checkURL(client, j, time.Duration(*timeoutSec)*time.Second)
			}
		}()
	}

	go func() {
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)
	}()

	go func() {
		wg.Wait()
		close(resCh)
	}()

	results := make([]Result, 0, len(jobs))
	for r := range resCh {
		results = append(results, r)
	}

	if err := writeReport(*outPath, results); err != nil {
		fmt.Println("write report error:", err)
		os.Exit(1)
	}

	fmt.Printf("done: %d urls checked | workers=%d | timeout=%ds | cpu=%d\n", len(results), *workers, *timeoutSec, runtime.NumCPU())
}

func readJobs(path string) ([]Job, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, fmt.Errorf("no sheet found")
	}
	sheet := sheets[0]

	rows, err := f.GetRows(sheet)
	if err != nil {
		return nil, err
	}

	nameIdx := -1
	urlIdx := -1
	startRow := 0
	if len(rows) > 0 {
		for i, cell := range rows[0] {
			h := strings.TrimSpace(strings.ToLower(cell))
			if h == "name" {
				nameIdx = i
			}
			if h == "url" {
				urlIdx = i
			}
		}
		if nameIdx != -1 && urlIdx != -1 {
			startRow = 1
		}
	}
	if nameIdx == -1 {
		nameIdx = 0
	}
	if urlIdx == -1 {
		urlIdx = 1
	}

	out := make([]Job, 0)
	for r := startRow; r < len(rows); r++ {
		row := rows[r]
		var name, u string
		if nameIdx < len(row) {
			name = strings.TrimSpace(row[nameIdx])
		}
		if urlIdx < len(row) {
			u = strings.TrimSpace(row[urlIdx])
		}
		if name == "" && u == "" {
			continue
		}
		if u == "" {
			out = append(out, Job{Name: name, URL: u})
			continue
		}
		out = append(out, Job{Name: name, URL: u})
	}
	return out, nil
}

func newHTTPClient(timeout time.Duration, insecure bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}

	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   50,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: insecure,
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func checkURL(client *http.Client, job Job, timeout time.Duration) Result {
	orig := strings.TrimSpace(job.URL)
	if orig == "" {
		return Result{Name: job.Name, URL: job.URL, Status: "MISSING_URL", StatusCode: 0, Elapsed: 0}
	}

	u1, hadScheme := normalizeURL(orig)
	start := time.Now()
	code, status, elapsed := doRequest(client, u1, timeout)
	if status == "OFFLINE" && !hadScheme {
		u2, _ := normalizeURLWithScheme(orig, "http")
		code2, status2, elapsed2 := doRequest(client, u2, timeout)
		if betterFallback(status, status2, code, code2) {
			return Result{Name: job.Name, URL: u2, Status: formatStatus(status2, code2), StatusCode: code2, Elapsed: elapsed2}
		}
	}
	_ = start
	return Result{Name: job.Name, URL: u1, Status: formatStatus(status, code), StatusCode: code, Elapsed: elapsed}
}

func doRequest(client *http.Client, target string, timeout time.Duration) (int, string, time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return 0, "BAD_URL", 0
	}
	req.Header.Set("User-Agent", "GoWebChecker/1.0")

	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
		return resp.StatusCode, classifyStatusCode(resp.StatusCode), elapsed
	}

	if err != nil {
		if isTimeoutErr(err) {
			return 0, "TIMEOUT", elapsed
		}
		if shouldFallbackToGET(err) {
			return doGET(client, target, timeout)
		}
		return 0, "OFFLINE", elapsed
	}
	return 0, "OFFLINE", elapsed
}

func doGET(client *http.Client, target string, timeout time.Duration) (int, string, time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "BAD_URL", 0
	}
	req.Header.Set("User-Agent", "GoWebChecker/1.0")
	req.Header.Set("Range", "bytes=0-0")

	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)

	if err != nil {
		if isTimeoutErr(err) {
			return 0, "TIMEOUT", elapsed
		}
		return 0, "OFFLINE", elapsed
	}
	if resp != nil {
		_ = resp.Body.Close()
		return resp.StatusCode, classifyStatusCode(resp.StatusCode), elapsed
	}
	return 0, "OFFLINE", elapsed
}

func classifyStatusCode(code int) string {
	if code >= 200 && code <= 399 {
		return "ONLINE"
	}
	if code >= 400 && code <= 599 {
		return "OFFLINE"
	}
	return "UNKNOWN"
}

func formatStatus(s string, code int) string {
	if s == "ONLINE" && code > 0 {
		return fmt.Sprintf("ONLINE (%d)", code)
	}
	if s == "OFFLINE" && code > 0 {
		return fmt.Sprintf("OFFLINE (%d)", code)
	}
	if s == "TIMEOUT" {
		return "TIMEOUT"
	}
	if s == "BAD_URL" {
		return "BAD_URL"
	}
	if s == "MISSING_URL" {
		return "MISSING_URL"
	}
	if code > 0 {
		return fmt.Sprintf("%s (%d)", s, code)
	}
	return s
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errorsIsContextDeadline(err) {
		return true
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "timeout") || strings.Contains(s, "deadline exceeded")
}

func errorsIsContextDeadline(err error) bool {
	if err == context.DeadlineExceeded {
		return true
	}
	type causer interface{ Unwrap() error }
	for err != nil {
		if err == context.DeadlineExceeded {
			return true
		}
		u, ok := err.(causer)
		if !ok {
			break
		}
		err = u.Unwrap()
	}
	return false
}

func shouldFallbackToGET(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "method not allowed") {
		return true
	}
	if strings.Contains(s, "status code 405") {
		return true
	}
	return false
}

func normalizeURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw, false
	}
	if hasScheme(raw) {
		return raw, true
	}
	u, _ := normalizeURLWithScheme(raw, "https")
	return u, false
}

func normalizeURLWithScheme(raw, scheme string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw, false
	}
	if hasScheme(raw) {
		return raw, true
	}
	r := strings.TrimPrefix(raw, "//")
	return scheme + "://" + r, false
}

func hasScheme(s string) bool {
	re := regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+\-.]*://`)
	return re.MatchString(s)
}

func betterFallback(status1, status2 string, code1, code2 int) bool {
	if status2 == "ONLINE" && status1 != "ONLINE" {
		return true
	}
	if status2 == "TIMEOUT" && status1 == "OFFLINE" {
		return false
	}
	if status2 == status1 {
		return code2 > 0 && code1 == 0
	}
	return false
}

func writeReport(path string, results []Result) error {
	f := excelize.NewFile()
	sheet := "Result"
	f.SetSheetName("Sheet1", sheet)

	headerStyle, _ := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "FFFFFF"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"1F2937"}, Pattern: 1},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	onlineStyle, _ := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "065F46"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"D1FAE5"}, Pattern: 1},
		Alignment: &excelize.Alignment{Horizontal: "center"},
	})
	offlineStyle, _ := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "7F1D1D"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"FEE2E2"}, Pattern: 1},
		Alignment: &excelize.Alignment{Horizontal: "center"},
	})
	timeoutStyle, _ := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "7C2D12"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"FFEDD5"}, Pattern: 1},
		Alignment: &excelize.Alignment{Horizontal: "center"},
	})
	defaultCenter, _ := f.NewStyle(&excelize.Style{
		Alignment: &excelize.Alignment{Horizontal: "center"},
	})

	_ = f.SetCellValue(sheet, "A1", "Name")
	_ = f.SetCellValue(sheet, "B1", "URL")
	_ = f.SetCellValue(sheet, "C1", "Status")
	_ = f.SetCellValue(sheet, "D1", "Response Time (ms)")
	_ = f.SetCellStyle(sheet, "A1", "D1", headerStyle)

	for i, r := range results {
		row := i + 2
		a := fmt.Sprintf("A%d", row)
		b := fmt.Sprintf("B%d", row)
		c := fmt.Sprintf("C%d", row)
		d := fmt.Sprintf("D%d", row)

		u := r.URL
		if u != "" {
			if _, err := url.ParseRequestURI(u); err != nil {
				u = r.URL
			}
		}

		_ = f.SetCellValue(sheet, a, r.Name)
		_ = f.SetCellValue(sheet, b, u)
		_ = f.SetCellValue(sheet, c, r.Status)
		_ = f.SetCellValue(sheet, d, float64(r.Elapsed.Milliseconds()))

		_ = f.SetCellStyle(sheet, d, d, defaultCenter)

		st := strings.ToUpper(r.Status)
		if strings.HasPrefix(st, "ONLINE") {
			_ = f.SetCellStyle(sheet, c, c, onlineStyle)
		} else if strings.HasPrefix(st, "TIMEOUT") {
			_ = f.SetCellStyle(sheet, c, c, timeoutStyle)
		} else if strings.HasPrefix(st, "MISSING_URL") || strings.HasPrefix(st, "BAD_URL") || strings.HasPrefix(st, "OFFLINE") || strings.HasPrefix(st, "UNKNOWN") {
			_ = f.SetCellStyle(sheet, c, c, offlineStyle)
		} else {
			_ = f.SetCellStyle(sheet, c, c, offlineStyle)
		}
	}

	_ = f.SetColWidth(sheet, "A", "A", 28)
	_ = f.SetColWidth(sheet, "B", "B", 55)
	_ = f.SetColWidth(sheet, "C", "C", 18)
	_ = f.SetColWidth(sheet, "D", "D", 20)

	_ = f.SetPanes(sheet, &excelize.Panes{
		Freeze:      true,
		Split:       true,
		XSplit:      0,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	})

	if err := f.SaveAs(path); err != nil {
		return err
	}
	return nil
}
