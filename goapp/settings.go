package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

type runtimeView struct {
	Provider         string
	BaseURL          string
	ClassifyModel    string
	ExplainModel     string
	APIKeyConfigured bool
	TermsSystem      string
	TermsUser        string
	ExplainSystem    string
	ExplainUser      string
}

type userView struct {
	ID                 int64
	Username           string
	Role               string
	Active             bool
	MustChangePassword bool
	LastLoginAt        sql.NullString
}

var promptPlaceholder = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

var allowedTermsPlaceholders = map[string]bool{"title": true, "body": true, "count": true, "body_chars": true}
var allowedExplainPlaceholders = map[string]bool{"term": true, "context": true, "wiki_text": true, "google_text": true}

func encryptionKey() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("KB_CONFIG_ENCRYPTION_KEY"))
	if raw == "" {
		return nil, errors.New("未配置 KB_CONFIG_ENCRYPTION_KEY")
	}
	key, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		key, err = base64.URLEncoding.DecodeString(raw)
	}
	if err != nil {
		key, err = base64.StdEncoding.DecodeString(raw)
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("KB_CONFIG_ENCRYPTION_KEY 必须是 32 字节的 base64 密钥")
	}
	return key, nil
}

func padBlock(blockSize int, value []byte) []byte {
	padding := blockSize - len(value)%blockSize
	out := append([]byte(nil), value...)
	for i := 0; i < padding; i++ {
		out = append(out, byte(padding))
	}
	return out
}

func unpadBlock(value []byte, blockSize int) ([]byte, error) {
	if len(value) == 0 || len(value)%blockSize != 0 {
		return nil, errors.New("密文长度不合法")
	}
	padding := int(value[len(value)-1])
	if padding == 0 || padding > blockSize || padding > len(value) {
		return nil, errors.New("密文填充不合法")
	}
	for _, b := range value[len(value)-padding:] {
		if int(b) != padding {
			return nil, errors.New("密文填充不合法")
		}
	}
	return value[:len(value)-padding], nil
}

// fernetEncrypt/fernetDecrypt 使用标准 Fernet 布局，让数据库密文可与 Python 版本互通。
func fernetEncrypt(plaintext string) (string, error) {
	key, err := encryptionKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key[16:])
	if err != nil {
		return "", err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	body := make([]byte, 0, 1+8+len(iv)+len(plaintext)+aes.BlockSize+32)
	body = append(body, 0x80)
	stamp := make([]byte, 8)
	binary.BigEndian.PutUint64(stamp, uint64(time.Now().Unix()))
	body = append(body, stamp...)
	body = append(body, iv...)
	ciphertext := make([]byte, len(padBlock(aes.BlockSize, []byte(plaintext))))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padBlock(aes.BlockSize, []byte(plaintext)))
	body = append(body, ciphertext...)
	mac := hmac.New(sha256.New, key[:16])
	mac.Write(body)
	body = append(body, mac.Sum(nil)...)
	return "fernet$" + base64.RawURLEncoding.EncodeToString(body), nil
}

func fernetDecrypt(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, "fernet$") {
		return "", errors.New("未知的 API Key 密文格式")
	}
	key, err := encryptionKey()
	if err != nil {
		return "", err
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, "fernet$"))
	if err != nil || len(body) < 1+8+aes.BlockSize+aes.BlockSize+sha256.Size {
		return "", errors.New("API Key 密文损坏")
	}
	macStart := len(body) - sha256.Size
	mac := hmac.New(sha256.New, key[:16])
	mac.Write(body[:macStart])
	if subtle.ConstantTimeCompare(mac.Sum(nil), body[macStart:]) != 1 {
		return "", errors.New("API Key 密文校验失败")
	}
	block, err := aes.NewCipher(key[16:])
	if err != nil {
		return "", err
	}
	ciphertext := body[1+8+aes.BlockSize : macStart]
	if len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("API Key 密文长度不合法")
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, body[1+8:1+8+aes.BlockSize]).CryptBlocks(plain, ciphertext)
	plain, err = unpadBlock(plain, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func validatePromptText(name, text string, allowed map[string]bool) error {
	if len([]rune(text)) > 20000 {
		return fmt.Errorf("%s 不能超过 20000 个字符", name)
	}
	for _, match := range promptPlaceholder.FindAllStringSubmatch(text, -1) {
		if !allowed[match[1]] {
			return fmt.Errorf("%s 使用了不支持的占位符 {{%s}}", name, match[1])
		}
	}
	return nil
}

func settingValue(db *sql.DB, key string) string {
	var value sql.NullString
	if db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&value) == nil && value.Valid {
		return value.String
	}
	return ""
}

func setSetting(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func applyRuntimeSettings(db *sql.DB, c *Config) error {
	provider := settingValue(db, "runtime.provider")
	baseURL := settingValue(db, "runtime.llm.base_url")
	classifyModel := settingValue(db, "runtime.llm.classify_model")
	explainModel := settingValue(db, "runtime.llm.explain_model")
	apiKey := settingValue(db, "runtime.llm.api_key")
	if provider != "" {
		c.LLM.Provider = provider
	}
	if baseURL != "" {
		c.LLM.BaseURL = baseURL
	}
	if classifyModel != "" {
		c.LLM.ClassifyModel = classifyModel
	}
	if explainModel != "" {
		c.LLM.ExplainModel = explainModel
	}
	if apiKey != "" {
		if strings.HasPrefix(apiKey, "fernet$") {
			decrypted, err := fernetDecrypt(apiKey)
			if err != nil {
				return fmt.Errorf("读取运行时 API Key 失败: %w", err)
			}
			c.LLM.APIKey = decrypted
		} else {
			c.LLM.APIKey = apiKey
		}
	}
	c.Prompts.TermsSystem = settingValue(db, "runtime.prompts.terms_system")
	c.Prompts.TermsUser = settingValue(db, "runtime.prompts.terms_user")
	c.Prompts.ExplainSystem = settingValue(db, "runtime.prompts.explain_system")
	c.Prompts.ExplainUser = settingValue(db, "runtime.prompts.explain_user")
	return nil
}

func runtimeViewFromConfig(c Config) runtimeView {
	return runtimeView{
		Provider:         c.LLM.Provider,
		BaseURL:          c.LLM.BaseURL,
		ClassifyModel:    c.LLM.ClassifyModel,
		ExplainModel:     c.LLM.ExplainModel,
		APIKeyConfigured: c.LLM.APIKey != "",
		TermsSystem:      configuredPrompt(c.Prompts.TermsSystem, defaultTermsSystem),
		TermsUser:        configuredPrompt(c.Prompts.TermsUser, defaultTermsUser),
		ExplainSystem:    configuredPrompt(c.Prompts.ExplainSystem, defaultExplainSystem),
		ExplainUser:      configuredPrompt(c.Prompts.ExplainUser, defaultExplainUser),
	}
}

func runtimeViewFromForm(form func(string) string, current runtimeView) runtimeView {
	view := current
	view.Provider = strings.TrimSpace(form("provider"))
	view.BaseURL = strings.TrimSpace(form("base_url"))
	view.ClassifyModel = strings.TrimSpace(form("classify_model"))
	view.ExplainModel = strings.TrimSpace(form("explain_model"))
	view.APIKeyConfigured = strings.TrimSpace(form("api_key")) != "" || current.APIKeyConfigured
	view.TermsSystem = form("terms_system")
	view.TermsUser = form("terms_user")
	view.ExplainSystem = form("explain_system")
	view.ExplainUser = form("explain_user")
	return view
}

func safeModelTestError(err error, apiKey string) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if apiKey != "" {
		message = strings.ReplaceAll(message, apiKey, "[已隐藏]")
	}
	if len([]rune(message)) > 300 {
		message = string([]rune(message)[:300]) + "…"
	}
	return message
}

func testRuntimeModels(baseURL, apiKey, classifyModel, explainModel string) error {
	baseURL = strings.TrimSpace(baseURL)
	classifyModel = strings.TrimSpace(classifyModel)
	explainModel = strings.TrimSpace(explainModel)
	if baseURL == "" {
		return errors.New("请先填写 Base URL")
	}
	if classifyModel == "" {
		return errors.New("请先填写分类模型")
	}
	if explainModel == "" {
		return errors.New("请先填写抽词与释义模型")
	}
	checks := []struct {
		label string
		model string
	}{
		{"分类模型", classifyModel},
		{"抽词与释义模型", explainModel},
	}
	var failures []string
	for _, check := range checks {
		if err := newLLM(baseURL, apiKey, check.model).TestConnection(check.model); err != nil {
			failures = append(failures, fmt.Sprintf("%s：%s", check.label, safeModelTestError(err, apiKey)))
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "；"))
	}
	return nil
}

func saveRuntimeSettings(db *sql.DB, form func(string) string, c *Config) error {
	provider := strings.TrimSpace(form("provider"))
	baseURL := strings.TrimSpace(form("base_url"))
	classifyModel := strings.TrimSpace(form("classify_model"))
	explainModel := strings.TrimSpace(form("explain_model"))
	termsSystem := form("terms_system")
	termsUser := form("terms_user")
	explainSystem := form("explain_system")
	explainUser := form("explain_user")
	for _, item := range []struct {
		name  string
		text  string
		allow map[string]bool
	}{{"抽词系统提示词", termsSystem, allowedTermsPlaceholders}, {"抽词业务模板", termsUser, allowedTermsPlaceholders}, {"释义系统提示词", explainSystem, allowedExplainPlaceholders}, {"释义业务模板", explainUser, allowedExplainPlaceholders}} {
		if err := validatePromptText(item.name, item.text, item.allow); err != nil {
			return err
		}
	}
	apiKey := strings.TrimSpace(form("api_key"))
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range []struct{ key, value string }{
		{"runtime.provider", provider},
		{"runtime.llm.base_url", baseURL},
		{"runtime.llm.classify_model", classifyModel},
		{"runtime.llm.explain_model", explainModel},
		{"runtime.prompts.terms_system", termsSystem},
		{"runtime.prompts.terms_user", termsUser},
		{"runtime.prompts.explain_system", explainSystem},
		{"runtime.prompts.explain_user", explainUser},
	} {
		if err := setSetting(tx, item.key, item.value); err != nil {
			return err
		}
	}
	if apiKey != "" {
		secret, err := fernetEncrypt(apiKey)
		if err != nil {
			return err
		}
		if err := setSetting(tx, "runtime.llm.api_key", secret); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return applyRuntimeSettings(db, c)
}

func adminSettingsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		renderRequest(w, r, "admin_settings", pageData{
			Title:   "模型与提示词 · 知识库中转站",
			Runtime: runtimeViewFromConfig(cfg),
		})
	}
}

func adminSettingsSaveHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		if err := saveRuntimeSettings(db, r.FormValue, &cfg); err != nil {
			redirect(w, r, "/admin/settings", "", err.Error())
			return
		}
		redirect(w, r, "/admin/settings", "运行时配置已保存", "")
	}
}

func adminSettingsTestHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		current := runtimeViewFromConfig(cfg)
		view := runtimeViewFromForm(r.FormValue, current)
		apiKey := strings.TrimSpace(r.FormValue("api_key"))
		if apiKey == "" {
			apiKey = cfg.LLM.APIKey
		}
		message := "分类模型和抽词与释义模型连接测试通过，配置尚未保存"
		data := pageData{Title: "模型与提示词 · 知识库中转站", Runtime: view, Msg: message}
		if err := testRuntimeModels(view.BaseURL, apiKey, view.ClassifyModel, view.ExplainModel); err != nil {
			data.Msg = ""
			data.Error = "连接测试失败：" + err.Error() + "。配置尚未保存"
		}
		renderRequest(w, r, "admin_settings", data)
	}
}

func listUsers(db *sql.DB) []userView {
	rows, err := db.Query(`SELECT id, username, role, is_active, must_change_password, last_login_at
		FROM users WHERE id<>0 ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []userView
	for rows.Next() {
		var item userView
		if rows.Scan(&item.ID, &item.Username, &item.Role, &item.Active, &item.MustChangePassword, &item.LastLoginAt) == nil {
			out = append(out, item)
		}
	}
	return out
}

func adminUsersHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		renderRequest(w, r, "admin_users", pageData{Title: "账户管理 · 知识库中转站", Users: listUsers(db)})
	}
}

func adminUserCreateHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		username := strings.TrimSpace(r.FormValue("username"))
		password := r.FormValue("password")
		if _, err := createUser(db, username, password, "user"); err != nil {
			redirect(w, r, "/admin/users", "", err.Error())
			return
		}
		redirect(w, r, "/admin/users", "普通用户已创建", "")
	}
}

func adminUserResetHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		id, err := parsePathID(r, "user_id")
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		hashed, err := hashPassword(r.FormValue("password"))
		if err != nil {
			redirect(w, r, "/admin/users", "", err.Error())
			return
		}
		if _, err := db.Exec("UPDATE users SET password_hash=?, must_change_password=1, updated_at=datetime('now') WHERE id=?", hashed, id); err != nil {
			redirect(w, r, "/admin/users", "", "密码重置失败")
			return
		}
		revokeUserSessions(db, id)
		redirect(w, r, "/admin/users", "密码已重置，下次登录需要修改", "")
	}
}

func adminUserToggleHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		id, err := parsePathID(r, "user_id")
		if err != nil || id <= 0 || (currentUser(r) != nil && currentUser(r).ID == id) {
			redirect(w, r, "/admin/users", "", "不能停用当前管理员")
			return
		}
		var active int
		if db.QueryRow("SELECT is_active FROM users WHERE id=?", id).Scan(&active) != nil {
			http.NotFound(w, r)
			return
		}
		next := 0
		if active == 0 {
			next = 1
		}
		db.Exec("UPDATE users SET is_active=?, updated_at=datetime('now') WHERE id=?", next, id)
		if next == 0 {
			revokeUserSessions(db, id)
		}
		redirect(w, r, "/admin/users", "用户状态已更新", "")
	}
}
