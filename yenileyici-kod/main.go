package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	args := os.Args[1:]
	// köhnə .old faylı (özünü yeniləmədən qalan) silinir
	_ = os.Remove(filepath.Join(appDir, "datax-yenileyici.exe.old"))
	if len(args) == 0 || strings.HasPrefix(args[0], "chrome-extension://") {
		nativeMode()
		return
	}
	switch strings.ToLower(strings.TrimLeft(args[0], "-/")) {
	case "install":
		src := ""
		for i := 1; i+1 < len(args); i++ {
			if strings.EqualFold(strings.TrimLeft(args[i], "-/"), "source") {
				src = args[i+1]
			}
		}
		os.Exit(install(src))
	case "register":
		os.Exit(registerOnly())
	case "check":
		logEcho = os.Stdout
		r := checkUpdate()
		b, _ := json.MarshalIndent(r, "", "  ")
		fmt.Println(string(b))
		if !r.Ok {
			os.Exit(1)
		}
	default:
		fmt.Println("İstifadə: datax-yenileyici.exe -install [-source qovluq] | -register | -check")
		os.Exit(1)
	}
}

// ---------------- Chrome ilə əlaqə (native messaging) ----------------
func readMsg(r io.Reader) (map[string]any, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	if n > 1<<20 {
		return nil, fmt.Errorf("mesaj çox böyükdür")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

func writeMsg(w io.Writer, v any) error {
	b, _ := json.Marshal(v)
	if err := binary.Write(w, binary.LittleEndian, uint32(len(b))); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}

func nativeMode() {
	in := bufio.NewReader(os.Stdin)
	m, err := readMsg(in)
	if err != nil {
		return
	}
	cmd, _ := m["cmd"].(string)
	var out any
	switch cmd {
	case "ping":
		c, _ := loadConfig()
		r := map[string]any{"ok": true, "host": HostVer}
		if c != nil {
			r["kanal"], r["ext"] = c.Kanal, c.extDir()
		}
		out = r
	case "check":
		out = checkUpdate()
	default:
		out = map[string]any{"ok": false, "error": "naməlum əmr"}
	}
	_ = writeMsg(os.Stdout, out)
	// Chrome bu proqramı işə sala bildi — köhnə (PowerShell, hər dəqiqə) tapşırığa daha ehtiyac yoxdur
	afterNative()
}

func afterNative() {
	mark := filepath.Join(appDir, "native-ok.txt")
	if st, err := os.Stat(mark); err == nil && time.Since(st.ModTime()) < 24*time.Hour {
		return
	}
	if c, err := loadConfig(); err == nil {
		if _, err := registerHost(c.extDir()); err != nil {
			logf("Qeydiyyat yenilənmədi: %v", err)
		}
	}
	if removeOldTask() {
		logf("Köhnə yeniləmə tapşırığı (PowerShell) silindi — yeniləmələri artıq DataX özü bu proqramla yoxlayır.")
	}
	_ = os.WriteFile(mark, []byte(time.Now().Format(time.RFC3339)), 0o644)
}

// ---------------- Köhnə yeniləyicidən keçid: qeydiyyat ----------------
func registerOnly() int {
	if err := placeSelf(); err != nil {
		logf("Yeni yeniləyici yerləşdirilmədi: %v", err)
		return 1
	}
	c, err := loadConfig()
	if err != nil {
		logf("%v", err)
		return 1
	}
	list, err := registerHost(c.extDir())
	if err != nil {
		logf("Yeni yeniləyici qeydiyyata alınmadı: %v", err)
		return 1
	}
	logf("Yeni yeniləyici qeydiyyata alındı (%d kimlik).", len(list))
	return 0
}

// Proqramı %LOCALAPPDATA%\DataXAdvisory-yə köçürür (artıq oradadırsa heç nə etmir)
func placeSelf() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dst := filepath.Join(appDir, "datax-yenileyici.exe")
	if strings.EqualFold(filepath.Clean(self), filepath.Clean(dst)) {
		return nil
	}
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return err
	}
	if exists(dst) && sha256File(dst) == sha256File(self) {
		return nil
	}
	if exists(dst) {
		_ = os.Remove(dst + ".old")
		if err := os.Rename(dst, dst+".old"); err != nil {
			return err
		}
	}
	return copyFile(self, dst)
}

// ---------------- Quraşdırma ----------------
func say(format string, a ...any) { fmt.Printf(format+"\n", a...) }

func install(src string) int {
	logEcho = nil
	self, _ := os.Executable()
	if src == "" {
		src = filepath.Dir(self)
	}
	src = strings.TrimRight(filepath.Clean(src), `\/`)
	low := strings.ToLower(src)
	if strings.Contains(low, `\temp\`) && (strings.Contains(low, ".zip") || strings.Contains(low, `\temp1_`) || strings.Contains(low, `\rar$`)) {
		say("")
		say("DİQQƏT: quraşdırma zip faylının içindən işə salınıb.")
		say("Əvvəlcə zip faylına sağ düymə ilə basın → \"Extract All...\" (\"Извлечь все...\"),")
		say("sonra açılan adi qovluqdakı qurasdir.bat faylını işə salın.")
		return 2
	}
	say("DataX Advisory quraşdırılır...")
	logf("Quraşdırma başladı (mənbə: %s)", src)
	if err := placeSelf(); err != nil {
		say("XƏTA: yeniləyici proqram köçürülmədi: %v", err)
		logf("Quraşdırma: proqram köçürülmədi: %v", err)
		return 1
	}
	if !exists(filepath.Join(appDir, "ayarlar.json")) {
		if err := copyFile(filepath.Join(src, "ayarlar.json"), filepath.Join(appDir, "ayarlar.json")); err != nil {
			say("XƏTA: ayarlar.json tapılmadı: %v", err)
			return 1
		}
	}
	c, err := loadConfig()
	if err != nil {
		say("XƏTA: %v", err)
		return 1
	}
	ext := c.extDir()
	if c.ExtDir == "" && !strings.EqualFold(ext, filepath.Join(appDir, "extension")) {
		c.ExtDir = ext
		_ = c.save()
	}
	// Paketdəki DataX versiyası (qurulandan yenidirsə)
	if zips, _ := filepath.Glob(filepath.Join(src, "datax-advisory*.zip")); len(zips) > 0 {
		best, bestV := "", ""
		for _, z := range zips {
			if v := zipVersion(z); best == "" || cmpVer(v, bestV) > 0 {
				best, bestV = z, v
			}
		}
		_, cur := manifestInfo(ext)
		if cur == "" || cmpVer(bestV, cur) > 0 {
			zb, err := os.ReadFile(best)
			if err == nil {
				_, err = installZip(zb, ext, bestV)
			}
			if err != nil {
				say("XƏTA: DataX faylları yazılmadı: %v", err)
				logf("Quraşdırma: DataX faylları yazılmadı: %v", err)
				return 1
			}
			logf("Paketdəki versiya quruldu: %s -> %s", orDash(cur), bestV)
		}
	}
	writeChannelMark(ext, c)
	list, err := registerHost(ext)
	if err != nil {
		say("XƏTA: yeniləyici Chrome üçün qeydiyyata alınmadı: %v", err)
		logf("Quraşdırma: qeydiyyat alınmadı: %v", err)
		return 1
	}
	logf("Yeniləyici qeydiyyata alındı (%d kimlik).", len(list))
	if removeOldTask() {
		logf("Köhnə yeniləmə tapşırığı (PowerShell/wscript) silindi — yeniləmələri bu proqram edir.")
	}
	if r := checkUpdate(); r.Error != "" {
		logf("Quraşdırma: yenilik yoxlanmadı: %s", r.Error)
	}
	_, v := manifestInfo(ext)
	say("")
	say("DataX %s quruldu: %s", v, ext)
	loaded := func() bool {
		for _, x := range findChromeDataX() {
			if strings.EqualFold(strings.TrimRight(x.Path, `\/`), strings.TrimRight(ext, `\/`)) {
				return true
			}
		}
		return false
	}
	if loaded() {
		_, _ = registerHost(ext)
		say("")
		say("==================================================")
		say(" ✓ HAZIRDIR. Chrome DataX-i bu qovluqdan yükləyir.")
		say("   Yeniləmələr bundan sonra özü gələcək.")
		say("==================================================")
		logf("Quraşdırma bitdi: Chrome DataX-i düzgün qovluqdan yükləyir.")
		return 0
	}
	setClipboard(ext)
	openChromeExtensions()
	say("")
	say("İndi Chrome-da (chrome://extensions səhifəsi açılır):")
	say("  1. Sağ yuxarıda \"Developer mode\" (\"Режим разработчика\") düyməsini açın.")
	say("  2. \"Load unpacked\" (\"Загрузить распакованное расширение\") basın.")
	say("  3. Ünvan sətrinə Ctrl+V basın (ünvan artıq kopyalanıb) və \"Select Folder\" basın:")
	say("     %s", ext)
	say("")
	say("Gözləyirəm... (bu pəncərəni bağlamayın)")
	for t0 := time.Now(); time.Since(t0) < 15*time.Minute; time.Sleep(3 * time.Second) {
		if loaded() {
			_, _ = registerHost(ext)
			say("")
			say("==================================================")
			say(" ✓ QURAŞDIRMA DÜZGÜNDÜR. Chrome DataX-i yüklədi.")
			say("   DataX ikonuna basın, telefon nömrənizi yazın.")
			say("==================================================")
			logf("Quraşdırma bitdi: Chrome DataX-i yüklədi.")
			return 0
		}
	}
	say("Chrome-da DataX hələ yüklənməyib. Yükləyəndən sonra qurasdir.bat-ı yenidən işə salın.")
	return 0
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
