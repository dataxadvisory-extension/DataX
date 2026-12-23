// DataX Advisory yeniləyicisi (Windows proqramı).
// İki rejim:
//  1. Chrome-un "native messaging" köməkçisi: DataX əlavəsi özü işə salır və yenilik soruşur (chrome-extension://... arqumenti ilə).
//  2. Quraşdırıcı / əl ilə yoxlama: -install, -register, -check.
//
// Portallara heç nə göndərmir: yalnız GitHub-dan imzalı versiyanı yükləyir və DataX qovluğuna yazır.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const HostVer = "3"
const HostName = "az.datax.yenileyici"
const TaskName = "DataX Advisory yenileme"

var appDir string

func init() {
	if d := os.Getenv("DX_APPDIR"); d != "" { // testlər üçün
		appDir = d
	} else {
		appDir = filepath.Join(os.Getenv("LOCALAPPDATA"), "DataXAdvisory")
	}
}

// ---------------- Jurnal ----------------
var logEcho io.Writer // quraşdırmada ekrana da yazılır

func logf(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	if logEcho != nil {
		fmt.Fprintln(logEcho, msg)
	}
	_ = os.MkdirAll(appDir, 0o755)
	f := filepath.Join(appDir, "yenileme.log")
	if st, err := os.Stat(f); err == nil && st.Size() > 200*1024 {
		if b, err := os.ReadFile(f); err == nil {
			lines := strings.Split(string(b), "\n")
			if len(lines) > 300 {
				lines = lines[len(lines)-300:]
			}
			_ = os.WriteFile(f, []byte(strings.Join(lines, "\n")), 0o644)
		}
	}
	if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintf(fh, "%s  [exe] %s\r\n", time.Now().Format("2006-01-02 15:04:05"), msg)
		fh.Close()
	}
}

// ---------------- Köməkçilər ----------------
func stripBOM(b []byte) []byte { return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}) }

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(stripBOM(b), v)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// "1.90" → [1 90]; müqayisə PowerShell [version] kimi
func parseVer(s string) []int {
	var out []int
	for _, p := range strings.Split(strings.TrimSpace(s), ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return []int{0}
		}
		out = append(out, n)
	}
	return out
}
func cmpVer(a, b string) int {
	x, y := parseVer(a), parseVer(b)
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			if p < q {
				return -1
			}
			return 1
		}
	}
	return 0
}

func manifestInfo(dir string) (name, ver string) {
	var m struct{ Name, Version string }
	if err := readJSON(filepath.Join(dir, "manifest.json"), &m); err != nil {
		return "", ""
	}
	return m.Name, m.Version
}

func sha256File(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Chrome "Load unpacked" əlavəsinin kimliyi qovluq ünvanından hesablanır (Windows: UTF-16 baytları, disk hərfi böyük)
func chromeIDForPath(p string) string {
	if len(p) >= 2 && p[1] == ':' && p[0] >= 'a' && p[0] <= 'z' {
		p = strings.ToUpper(p[:1]) + p[1:]
	}
	var raw []byte
	if os.PathSeparator == '\\' {
		u := utf16.Encode([]rune(p))
		raw = make([]byte, len(u)*2)
		for i, c := range u {
			raw[2*i], raw[2*i+1] = byte(c), byte(c>>8)
		}
	} else {
		raw = []byte(p)
	}
	h := sha256.Sum256(raw)
	id := make([]byte, 32)
	for i := 0; i < 16; i++ {
		id[2*i], id[2*i+1] = 'a'+h[i]>>4, 'a'+h[i]&15
	}
	return string(id)
}

// ---------------- Ayarlar ----------------
type Config struct {
	raw       map[string]any
	UpdateURL string
	N, E      string
	Kanal     string
	ExtDir    string
}

func loadConfig() (*Config, error) {
	var raw map[string]any
	if err := readJSON(filepath.Join(appDir, "ayarlar.json"), &raw); err != nil {
		return nil, fmt.Errorf("ayarlar.json oxunmadı: %v", err)
	}
	c := &Config{raw: raw}
	c.UpdateURL, _ = raw["updateUrl"].(string)
	c.Kanal, _ = raw["kanal"].(string)
	c.ExtDir, _ = raw["extDir"].(string)
	if pk, ok := raw["publicKey"].(map[string]any); ok {
		c.N, _ = pk["n"].(string)
		c.E, _ = pk["e"].(string)
	}
	if c.UpdateURL == "" || c.N == "" {
		return nil, errors.New("ayarlar.json natamamdır")
	}
	return c, nil
}

func (c *Config) save() error {
	if c.ExtDir != "" {
		c.raw["extDir"] = c.ExtDir
	}
	b, _ := json.MarshalIndent(c.raw, "", "  ")
	return os.WriteFile(filepath.Join(appDir, "ayarlar.json"), b, 0o644)
}

func (c *Config) test() bool { return strings.EqualFold(c.Kanal, "test") }

// DataX-in qovluğu: ayarlarda yazılan, Chrome-un yüklədiyi və ya adi yer
func (c *Config) extDir() string {
	def := filepath.Join(appDir, "extension")
	if c.ExtDir != "" && exists(filepath.Join(c.ExtDir, "manifest.json")) {
		return c.ExtDir
	}
	if exists(filepath.Join(def, "manifest.json")) {
		return def
	}
	if found := findChromeDataX(); len(found) > 0 {
		return found[0].Path
	}
	return def
}

// ---------------- Chrome ayarlarından DataX-in tapılması ----------------
type chromeExt struct {
	ID, Path, Ver string
}

func chromeUserData() string {
	if d := os.Getenv("DX_CHROMEDATA"); d != "" {
		return d
	}
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "User Data")
}

func findChromeDataX() []chromeExt {
	root := chromeUserData()
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []chromeExt
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		for _, pf := range []string{"Secure Preferences", "Preferences"} {
			var pref struct {
				Extensions struct {
					Settings map[string]struct {
						Path string `json:"path"`
					} `json:"settings"`
				} `json:"extensions"`
			}
			if readJSON(filepath.Join(root, e.Name(), pf), &pref) != nil {
				continue
			}
			for id, s := range pref.Extensions.Settings {
				if s.Path == "" || !filepath.IsAbs(s.Path) || seen[id+"|"+s.Path] {
					continue
				}
				name, ver := manifestInfo(s.Path)
				if strings.HasPrefix(name, "DataX") {
					seen[id+"|"+s.Path] = true
					out = append(out, chromeExt{id, s.Path, ver})
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return cmpVer(out[i].Ver, out[j].Ver) > 0 })
	return out
}

// ---------------- Native messaging köməkçisinin qeydiyyatı ----------------
func hostJSONPath() string { return filepath.Join(appDir, HostName+".json") }

func registerHost(extDir string) ([]string, error) {
	exe := filepath.Join(appDir, "datax-yenileyici.exe")
	ids := map[string]bool{chromeIDForPath(extDir): true}
	for _, x := range findChromeDataX() {
		ids[x.ID] = true
	}
	var old struct {
		Origins []string `json:"allowed_origins"`
	}
	if readJSON(hostJSONPath(), &old) == nil {
		for _, o := range old.Origins {
			if m := regexp.MustCompile(`^chrome-extension://([a-p]{32})/$`).FindStringSubmatch(o); m != nil {
				ids[m[1]] = true
			}
		}
	}
	var list []string
	for id := range ids {
		list = append(list, "chrome-extension://"+id+"/")
	}
	sort.Strings(list)
	h := map[string]any{"name": HostName, "description": "DataX Advisory yeniləyicisi", "path": exe, "type": "stdio", "allowed_origins": list}
	b, _ := json.MarshalIndent(h, "", "  ")
	if err := os.WriteFile(hostJSONPath(), b, 0o644); err != nil {
		return nil, err
	}
	if err := regSetHost(hostJSONPath()); err != nil {
		return nil, fmt.Errorf("reyestr: %v", err)
	}
	return list, nil
}

// ---------------- Şəbəkə ----------------
var client = &http.Client{Timeout: 60 * time.Second}

func httpGet(url string, hdr map[string]string) ([]byte, int, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "DataX-yenileyici")
	req.Header.Set("Cache-Control", "no-cache")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if r.StatusCode != 200 {
		return b, r.StatusCode, fmt.Errorf("HTTP %d", r.StatusCode)
	}
	return b, 200, err
}

// Yenilik faylı (4–5 MB) ayrıca yüklənir (23.12.2026: zəif internetdə 60 saniyəyə çatmırdı və hər dəfə sıfırdan başlayırdı).
// Yüklənən hissə diskdə qalır: internet kəsilsə, Chrome bağlansa və ya vaxt bitsə, növbəti yoxlama qaldığı yerdən davam edir.
var (
	dlMax   = 10 * time.Minute
	dlStall = 45 * time.Second
)
var dlClient = &http.Client{} // ümumi vaxt həddi yoxdur: həddi context qoyur

func partFile(sha string) string {
	return filepath.Join(appDir, "yukle-"+strings.ToLower(sha)[:16]+".part")
}

// Köhnə versiyaların yarımçıq faylları silinir
func cleanParts(keep string) {
	l, _ := filepath.Glob(filepath.Join(appDir, "yukle-*.part"))
	for _, f := range l {
		if f != keep {
			_ = os.Remove(f)
		}
	}
}

func download(url, sha string) ([]byte, error) {
	if !regexp.MustCompile(`^[0-9a-fA-F]{64}$`).MatchString(sha) {
		return nil, errors.New("yoxlama cəmi düzgün deyil")
	}
	part := partFile(sha)
	cleanParts(part)
	ctx, cancel := context.WithTimeout(context.Background(), dlMax)
	defer cancel()
	stall := time.AfterFunc(dlStall, cancel)
	defer stall.Stop()
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	at, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "DataX-yenileyici")
	req.Header.Set("Accept-Encoding", "identity")
	if at > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", at))
	}
	r, err := dlClient.Do(req)
	if err != nil {
		return nil, dlErr(err, at, -1)
	}
	defer r.Body.Close()
	total := int64(-1)
	switch r.StatusCode {
	case 206:
		var a, b int64
		if n, _ := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &a, &b, &total); n != 3 || a != at {
			_ = f.Truncate(0)
			return nil, errors.New("server faylın davamını düzgün vermədi")
		}
	case 200: // davam dəstəklənmir və ya başlanğıcdır
		if err := f.Truncate(0); err != nil {
			return nil, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		at, total = 0, r.ContentLength
	case 416: // fayl artıq tam yüklənib (və ya hissə səhvdir — yoxlama cəmi göstərəcək)
	default:
		return nil, fmt.Errorf("HTTP %d", r.StatusCode)
	}
	if r.StatusCode != 416 {
		buf := make([]byte, 64<<10)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				stall.Reset(dlStall)
				if _, e := f.Write(buf[:n]); e != nil {
					return nil, e
				}
				at += int64(n)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, dlErr(err, at, total)
			}
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(b)
	if hex.EncodeToString(h[:]) != strings.ToLower(sha) {
		_ = f.Truncate(0) // korlanmış hissə saxlanılmır, növbəti dəfə sıfırdan
	}
	return b, nil
}

func dlErr(err error, at, total int64) error {
	mb := func(n int64) string { return strings.Replace(fmt.Sprintf("%.1f", float64(n)/1048576), ".", ",", 1) }
	s := mb(at) + " MB yükləndi"
	if total > 0 {
		s = mb(at) + " / " + mb(total) + " MB yükləndi"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New(s + ", internet zəifdir, davam ediləcək")
	}
	return errors.New(s + ", davam ediləcək (" + shortErr(err) + ")")
}

type verInfo struct {
	Version string `json:"version"`
	File    string `json:"file"`
	Sha256  string `json:"sha256"`
	Sig     string `json:"sig"`
}

func b64u(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// Yeni (2-ci) açıq açar — köhnə gizli açar sızdığı üçün dəyişdirildi (2026-12-07).
// Keçid dövründə həm ayarlar.json-dakı, həm bu açar qəbul olunur; növbəti mərhələdə köhnəsi çıxarılacaq.
const newKeyN = "s5jMbxX0-zpYWH0gKszBxlCuhqVbt_QWUqOve18CjE4Z3BWnMnEXv9YXqBqmFXLLBAmNs2HPlFBAs6WLcih_emKYQPBGpCE2f9JjAg4NxtvhS5Kz5OkDSrp8-bdb15jTtcJ1euIy6advHhuu3vUiz32y8VWNGt_z-QkeYS5sZyx5cdS_TwRlMMcRJ4gshptc2keacEMc2CYGO2sjO4_4aibqnzEX80GrUX3gs2TN0wHwnw1An8FWeROe_rIv136v45L-PWetxkResaJZpXPI16DuusR_OsLiUPJI_bWM2ZgTwSBiVWhiTmVZyV0e9T7y_o74lEZbGFBgRTzNk2RIOw"
const newKeyE = "AQAB"

func verifyWith(n, e, text, sig string) bool {
	nb, err1 := b64u(n)
	eb, err2 := b64u(e)
	sb, err3 := b64u(sig)
	if err1 != nil || err2 != nil || err3 != nil || len(nb) == 0 {
		return false
	}
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
	h := sha256.Sum256([]byte(text))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sb) == nil
}

func verifySig(c *Config, text, sig string) bool {
	return verifyWith(newKeyN, newKeyE, text, sig) || verifyWith(c.N, c.E, text, sig)
}

// Hər iki kanalda: GitHub-dan son dəyişikliyin SHA-sı — raw ".../main/..." keşi (5 dəq.) yeniliyi gecikdirməsin.
// ETag ilə soruşulur: dəyişiklik yoxdursa GitHub 304 qaytarır və bu, saatlıq limitə sayılmır (hər dəqiqə yoxlamaq olar).
func sourceBase(c *Config) (string, string) {
	base := strings.TrimRight(c.UpdateURL, "/")
	m := regexp.MustCompile(`^https://raw\.githubusercontent\.com/([^/]+)/([^/]+)/([^/]+)$`).FindStringSubmatch(base)
	if m == nil {
		return base, ""
	}
	// GitHub limiti dolubsa (eyni ofisdə çox kompüter), limit yenilənənə qədər birbaşa raw ünvanından oxunur
	wait := filepath.Join(appDir, "gh-gozle.txt")
	if b, err := os.ReadFile(wait); err == nil {
		if t, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && time.Now().Unix() < t {
			return base, ""
		}
	}
	cache := filepath.Join(appDir, "gh-sha.txt") // 1-ci sətir ETag, 2-ci sətir SHA
	var etag, oldSha string
	if b, err := os.ReadFile(cache); err == nil {
		l := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)
		if len(l) == 2 {
			etag, oldSha = strings.TrimSpace(l[0]), strings.TrimSpace(l[1])
		}
	}
	hdr := map[string]string{"Accept": "application/vnd.github.sha"}
	if etag != "" && oldSha != "" {
		hdr["If-None-Match"] = etag
	}
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/"+m[1]+"/"+m[2]+"/commits/"+m[3], nil)
	req.Header.Set("User-Agent", "DataX-yenileyici")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	sha := ""
	if r, err := client.Do(req); err == nil {
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		switch r.StatusCode {
		case 304:
			sha = oldSha
		case 403, 429:
			t := time.Now().Add(15 * time.Minute).Unix()
			if rs, err := strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && rs > time.Now().Unix() && rs < t+3600 {
				t = rs
			}
			_ = os.WriteFile(wait, []byte(strconv.FormatInt(t, 10)), 0o644)
		case 200:
			sha = strings.TrimSpace(string(body))
			if et := r.Header.Get("ETag"); et != "" && regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
				_ = os.WriteFile(cache, []byte(et+"\n"+sha), 0o644)
			}
		}
	}
	if regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
		return "https://raw.githubusercontent.com/" + m[1] + "/" + m[2] + "/" + sha, sha
	}
	return base, ""
}

// ---------------- Yeniləmə ----------------
type Result struct {
	Ok      bool   `json:"ok"`
	Host    string `json:"host"`
	Cur     string `json:"cur,omitempty"`
	Latest  string `json:"latest,omitempty"`
	Updated bool   `json:"updated"`
	Busy    bool   `json:"busy,omitempty"`
	Kanal   string `json:"kanal,omitempty"`
	Netice  string `json:"netice,omitempty"`
	Error   string `json:"error,omitempty"`
}

func lock() (func(), bool) {
	_ = os.MkdirAll(appDir, 0o755)
	p := filepath.Join(appDir, "yenile.lock")
	if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > lockStale(p) {
		_ = os.Remove(p)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, false
	}
	_, _ = f.WriteString("h" + HostVer)
	f.Close()
	// Uzun yükləmədə kilid canlı saxlanılır; proqram yarıda bağlansa, 2 dəqiqəyə özü açılır (əvvəl 10 dəqiqə gözləyirdi)
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case n := <-t.C:
				_ = os.Chtimes(p, n, n)
			}
		}
	}()
	return func() { close(stop); _ = os.Remove(p) }, true
}

// Köhnə yeniləyicinin kilidi yenilənmir (boş fayl) — ona əvvəlki kimi 10 dəqiqə vaxt verilir
func lockStale(p string) time.Duration {
	if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
		return 2 * time.Minute
	}
	return 10 * time.Minute
}

func checkUpdate() Result {
	res := Result{Host: HostVer}
	c, err := loadConfig()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Kanal = map[bool]string{true: "test", false: "stable"}[c.test()]
	unlock, ok := lock()
	if !ok {
		res.Ok, res.Busy, res.Netice = true, true, "başqa yoxlama gedir"
		return res
	}
	defer unlock()
	ext := c.extDir()
	_, cur := manifestInfo(ext)
	res.Cur = cur
	defer func() { heartbeat(ext, res) }()

	src, sha := sourceBase(c)
	// Bu SHA ilə artıq yoxlanılıb və DataX ən son versiyadadırsa, heç nə yükləmə (hər dəqiqəlik yoxlama yüngül olsun)
	okFile := filepath.Join(appDir, "son-yoxlama.txt")
	mark := sha + "|" + cur + "|" + res.Kanal
	if sha != "" {
		if b, err := os.ReadFile(okFile); err == nil && strings.TrimSpace(string(b)) == mark {
			res.Ok, res.Latest, res.Netice = true, cur, "ən son versiya ("+cur+")"
			return res
		}
	}
	t := strconv.FormatInt(time.Now().UnixNano(), 10)
	get := func(name string) (*verInfo, error) {
		b, _, err := httpGet(src+"/"+name+"?t="+t, nil)
		if err != nil {
			return nil, err
		}
		var v verInfo
		if err := json.Unmarshal(stripBOM(b), &v); err != nil {
			return nil, err
		}
		return &v, nil
	}
	vj, err := get("version.json")
	if err != nil {
		res.Error = "yenilik yoxlanmadı: " + err.Error()
		return res
	}
	if c.test() {
		if tj, err := get("test.json"); err == nil && cmpVer(tj.Version, vj.Version) > 0 {
			vj = tj
		}
	}
	res.Latest = vj.Version
	if cur != "" && cmpVer(vj.Version, cur) <= 0 {
		res.Ok, res.Netice = true, "ən son versiya ("+cur+")"
		writeChannelMark(ext, c)
		if sha != "" {
			_ = os.WriteFile(okFile, []byte(mark), 0o644)
		}
		return res
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+\.zip$`).MatchString(vj.File) {
		res.Error = "version.json-da fayl adı düzgün deyil"
		return res
	}
	if !verifySig(c, "DATAX|"+vj.Version+"|"+vj.File+"|"+vj.Sha256, vj.Sig) {
		res.Error = "imza düzgün deyil: yenilik rədd edildi"
		return res
	}
	zb, err := download(src+"/"+vj.File, vj.Sha256)
	if err != nil {
		res.Error = "fayl yüklənmədi: " + err.Error()
		return res
	}
	h := sha256.Sum256(zb)
	if hex.EncodeToString(h[:]) != strings.ToLower(vj.Sha256) {
		res.Error = "faylın yoxlama cəmi uyğun deyil: yenilik rədd edildi"
		return res
	}
	v, err := installZip(zb, ext, vj.Version)
	if err != nil {
		res.Error = err.Error()
		logf("Yeniləmə alınmadı (%s → %s): %v", cur, vj.Version, err)
		return res
	}
	cleanParts("")
	writeChannelMark(ext, c)
	selfUpdate(ext)
	res.Ok, res.Updated, res.Netice = true, true, "yeniləndi "+cur+" -> "+v
	logf("Yeniləndi: %s -> %s (%s kanalı)", cur, v, res.Kanal)
	return res
}

func writeChannelMark(ext string, c *Config) {
	f := filepath.Join(ext, "kanal.json")
	if c.test() {
		_ = os.WriteFile(f, []byte(`{"kanal":"test"}`), 0o644)
	} else if exists(f) {
		_ = os.Remove(f)
	}
}

func heartbeat(ext string, r Result) {
	if !exists(filepath.Join(ext, "manifest.json")) {
		return
	}
	net := r.Netice
	if r.Error != "" {
		net = "xəta: " + r.Error
	}
	yer := "AppData"
	if !strings.HasPrefix(strings.ToLower(ext), strings.ToLower(appDir)) {
		yer = "xüsusi qovluq"
	}
	b, _ := json.Marshal(map[string]string{"son": time.Now().Format("2006-01-02 15:04"), "netice": net, "yer": yer, "usul": "exe" + HostVer})
	_ = os.WriteFile(filepath.Join(ext, "yenileyici.json"), b, 0o644)
}

// Zip-dəki versiyanı DataX qovluğuna yazır. Əvvəl hamısı yanındakı müvəqqəti qovluğa yazılır və yoxlanılır,
// sonra fayllar bir-bir dəyişdirilir; bir fayl belə yazılmasa, köhnə fayllar geri qaytarılır (DataX yarımçıq qalmır).
// manifest.json ən sonda yazılır — DataX yeniliyi bundan bilir.
func installZip(zb []byte, ext, expect string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(zb), int64(len(zb)))
	if err != nil {
		return "", fmt.Errorf("zip açılmadı: %v", err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := filepath.FromSlash(f.Name)
		if strings.Contains(f.Name, "..") || filepath.IsAbs(name) || strings.HasPrefix(f.Name, "/") {
			return "", fmt.Errorf("zip-də icazəsiz ad: %s", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return "", fmt.Errorf("zip oxunmadı (%s): %v", f.Name, err)
		}
		files[name] = b
	}
	man, ok := files["manifest.json"]
	if !ok {
		return "", errors.New("zip-də manifest.json yoxdur")
	}
	var mj struct{ Version string }
	_ = json.Unmarshal(stripBOM(man), &mj)
	if expect != "" && mj.Version != expect {
		return "", fmt.Errorf("zip içindəki versiya (%s) gözlənilən (%s) deyil", mj.Version, expect)
	}
	if err := os.MkdirAll(ext, 0o755); err != nil {
		return "", err
	}
	stage := strings.TrimRight(ext, `\/`) + ".dxyeni"
	_ = os.RemoveAll(stage)
	defer os.RemoveAll(stage)
	names := make([]string, 0, len(files))
	for n := range files {
		if n != "manifest.json" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	names = append(names, "manifest.json")
	// 1) müvəqqəti qovluğa yaz və yoxla
	var bad []string
	for _, n := range names {
		p := filepath.Join(stage, n)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, files[n], 0o644); err != nil {
			bad = append(bad, n+": "+shortErr(err))
			continue
		}
		if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, files[n]) {
			bad = append(bad, n+": yazılan fayl oxunmadı və ya fərqlidir")
		}
	}
	if len(bad) > 0 {
		return "", fmt.Errorf("%d fayl yazılmadı (antivirus mane ola bilər): %s", len(bad), strings.Join(first(bad, 3), "; "))
	}
	// 2) fayl-fayl dəyiş, köhnələri .dxold kimi saxla
	type moved struct{ dst, old string }
	var done []moved
	rollback := func() {
		for i := len(done) - 1; i >= 0; i-- {
			_ = os.Remove(done[i].dst)
			if done[i].old != "" {
				_ = os.Rename(done[i].old, done[i].dst)
			}
		}
	}
	for _, n := range names {
		src, dst := filepath.Join(stage, n), filepath.Join(ext, n)
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, files[n]) {
			continue // dəyişməyib
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		m := moved{dst: dst}
		if exists(dst) {
			m.old = dst + ".dxold"
			_ = os.Remove(m.old)
			if err := os.Rename(dst, m.old); err != nil {
				rollback()
				return "", fmt.Errorf("%s dəyişdirilmədi: %s", n, shortErr(err))
			}
		}
		if err := os.Rename(src, dst); err != nil {
			if m.old != "" {
				_ = os.Rename(m.old, dst)
			}
			rollback()
			return "", fmt.Errorf("%s yazılmadı: %s", n, shortErr(err))
		}
		done = append(done, m)
	}
	// 3) yoxla: hər fayl yerindədir və eynidir
	for _, n := range names {
		if b, err := os.ReadFile(filepath.Join(ext, n)); err != nil || !bytes.Equal(b, files[n]) {
			rollback()
			return "", fmt.Errorf("yazılandan sonra %s yoxa çıxdı və ya dəyişdi (antivirus?) — köhnə versiya saxlanıldı", n)
		}
	}
	for _, m := range done {
		if m.old != "" {
			_ = os.Remove(m.old)
		}
	}
	return mj.Version, nil
}

func first(a []string, n int) []string {
	if len(a) > n {
		return append(a[:n:n], fmt.Sprintf("və daha %d", len(a)-n))
	}
	return a
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && i+2 < len(s) {
		s = s[i+2:]
	}
	return s
}

// DataX versiyası ilə gələn yeni proqramı yerinə qoyur (işləyən faylın adı dəyişdirilir, sonra silinir)
func selfUpdate(ext string) {
	newExe := filepath.Join(ext, "yenileyici", "datax-yenileyici.exe")
	cur := filepath.Join(appDir, "datax-yenileyici.exe")
	if !exists(newExe) || !exists(cur) || sha256File(newExe) == sha256File(cur) {
		return
	}
	old := cur + ".old"
	_ = os.Remove(old)
	if err := os.Rename(cur, old); err != nil {
		logf("Yeniləyici özünü yeniləmədi: %v", err)
		return
	}
	if err := copyFile(newExe, cur); err != nil {
		_ = os.Rename(old, cur)
		logf("Yeniləyici özünü yeniləmədi: %v", err)
		return
	}
	logf("Yeniləyici proqram yeniləndi.")
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o755)
}
