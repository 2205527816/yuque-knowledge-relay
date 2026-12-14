package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
)

type User struct {
	ID                 int64
	Username           string
	Role               string
	Active             bool
	MustChangePassword bool
	CreatedAt          string
	UpdatedAt          string
	LastLoginAt        sql.NullString
}

type WebhookTokenView struct {
	ID         int64
	Label      string
	CreatedAt  string
	LastUsedAt sql.NullString
	RevokedAt  sql.NullString
}

type authState struct {
	User        *User
	CSRFToken   string
	CSRFHash    string
	SessionHash string
}

type authContextKey string

const authStateKey authContextKey = "knowledge-relay-auth"

const (
	sessionCookieName = "kb_session"
	csrfCookieName    = "kb_csrf"
	sessionLifetime   = 30 * 24 * time.Hour
)

func hashBytes(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < 8 {
		return errors.New("密码至少需要 8 个字符")
	}
	return nil
}

func hashPassword(password string) (string, error) {
	if err := validatePassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const n, r, p, keyLen = 16384, 8, 1, 32
	digest, err := scrypt.Key([]byte(password), salt, n, r, p, keyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	return fmt.Sprintf("scrypt$v1$N=%d,r=%d,p=%d$%s$%s", n, r, p, enc.EncodeToString(salt), enc.EncodeToString(digest)), nil
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "scrypt" || parts[1] != "v1" {
		return false
	}
	var n, r, p int
	if _, err := fmt.Sscanf(parts[2], "N=%d,r=%d,p=%d", &n, &r, &p); err != nil {
		return false
	}
	if n < 2 || r < 1 || p < 1 || n > 1<<20 || r > 64 || p > 16 {
		return false
	}
	enc := base64.RawURLEncoding
	salt, err := enc.DecodeString(parts[3])
	if err != nil {
		return false
	}
	expected, err := enc.DecodeString(parts[4])
	if err != nil {
		return false
	}
	actual, err := scrypt.Key([]byte(password), salt, n, r, p, len(expected))
	if err != nil || len(actual) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func cookieSecure() bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv("KB_COOKIE_SECURE")))
	return value != "false" && value != "0" && value != "no"
}

func setAuthCookie(w http.ResponseWriter, name, value string, httpOnly bool, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: httpOnly,
		Secure:   cookieSecure(),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearAuthCookies(w http.ResponseWriter) {
	setAuthCookie(w, sessionCookieName, "", true, -1)
	setAuthCookie(w, csrfCookieName, "", false, -1)
}

func getUserByUsername(db *sql.DB, username string) (*User, error) {
	var user User
	err := db.QueryRow(`SELECT id, username, role, is_active, must_change_password,
		created_at, updated_at, last_login_at FROM users WHERE username=?`, username).
		Scan(&user.ID, &user.Username, &user.Role, &user.Active, &user.MustChangePassword,
			&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func loadAuthState(db *sql.DB, r *http.Request) *authState {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil
	}
	tokenHash := hashBytes(cookie.Value)
	var state authState
	var user User
	err = db.QueryRow(`SELECT u.id, u.username, u.role, u.is_active, u.must_change_password,
		u.created_at, u.updated_at, u.last_login_at, s.csrf_hash
		FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=? AND s.expires_at > datetime('now') AND u.is_active=1`, tokenHash).
		Scan(&user.ID, &user.Username, &user.Role, &user.Active, &user.MustChangePassword,
			&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt, &state.CSRFHash)
	if err != nil {
		return nil
	}
	csrfCookie, _ := r.Cookie(csrfCookieName)
	if csrfCookie != nil {
		state.CSRFToken = csrfCookie.Value
	}
	state.User = &user
	state.SessionHash = tokenHash
	db.Exec("UPDATE sessions SET last_seen_at=datetime('now') WHERE token_hash=?", tokenHash)
	return &state
}

func currentAuth(r *http.Request) *authState {
	state, _ := r.Context().Value(authStateKey).(*authState)
	return state
}

func currentUser(r *http.Request) *User {
	if state := currentAuth(r); state != nil {
		return state.User
	}
	return nil
}

func ownerID(r *http.Request) int64 {
	if user := currentUser(r); user != nil {
		return user.ID
	}
	return 0
}

func csrfValid(r *http.Request) bool {
	state := currentAuth(r)
	if state == nil || state.CSRFHash == "" {
		return false
	}
	token := r.Header.Get("X-CSRF-Token")
	if token == "" {
		token = r.FormValue("_csrf")
	}
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashBytes(token)), []byte(state.CSRFHash)) == 1
}

func loadUserByID(db *sql.DB, id int64) (*User, error) {
	var user User
	err := db.QueryRow(`SELECT id, username, role, is_active, must_change_password,
		created_at, updated_at, last_login_at FROM users WHERE id=?`, id).
		Scan(&user.ID, &user.Username, &user.Role, &user.Active, &user.MustChangePassword,
			&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func createSessionForUser(db *sql.DB, w http.ResponseWriter, user *User) (*authState, error) {
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`INSERT INTO sessions (user_id, token_hash, csrf_hash, expires_at)
		VALUES (?, ?, ?, datetime('now', '+30 days'))`, user.ID, hashBytes(token), hashBytes(csrf))
	if err != nil {
		return nil, err
	}
	setAuthCookie(w, sessionCookieName, token, true, int(sessionLifetime/time.Second))
	setAuthCookie(w, csrfCookieName, csrf, false, int(sessionLifetime/time.Second))
	return &authState{User: user, CSRFToken: csrf, CSRFHash: hashBytes(csrf), SessionHash: hashBytes(token)}, nil
}

func createSession(db *sql.DB, w http.ResponseWriter, userID int64) error {
	user, err := loadUserByID(db, userID)
	if err != nil {
		return err
	}
	_, err = createSessionForUser(db, w, user)
	return err
}

func revokeSession(db *sql.DB, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		db.Exec("DELETE FROM sessions WHERE token_hash=?", hashBytes(cookie.Value))
	}
}

func revokeUserSessions(db *sql.DB, userID int64) {
	db.Exec("DELETE FROM sessions WHERE user_id=?", userID)
}

func createUser(db *sql.DB, username, password, role string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" || len(username) > 80 || strings.ContainsAny(username, " \t\r\n") {
		return nil, errors.New("用户名不能为空且不能包含空白")
	}
	if role != "admin" && role != "user" {
		return nil, errors.New("用户角色不合法")
	}
	hashed, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	res, err := db.Exec(`INSERT INTO users (username, password_hash, role, is_active, must_change_password)
		VALUES (?, ?, ?, 1, ?)`, username, hashed, role, boolInt(role == "user"))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Role: role, Active: true, MustChangePassword: role == "user"}, nil
}

func ensureBootstrapAdmin(db *sql.DB) error {
	var id int64
	err := db.QueryRow("SELECT id FROM users WHERE id<>0 ORDER BY id LIMIT 1").Scan(&id)
	if err == nil {
		return migrateOwnerRows(db, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	username := strings.TrimSpace(os.Getenv("KB_ADMIN_USERNAME"))
	password := os.Getenv("KB_ADMIN_PASSWORD")
	if username == "" && password == "" {
		return nil
	}
	if username == "" || password == "" {
		return errors.New("首次启用账户需要同时配置 KB_ADMIN_USERNAME 和 KB_ADMIN_PASSWORD")
	}
	user, err := createUser(db, username, password, "admin")
	if err != nil {
		return fmt.Errorf("创建初始管理员失败: %w", err)
	}
	return migrateOwnerRows(db, user.ID)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func basicChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Knowledge Relay", charset="UTF-8"`)
	http.Error(w, "需要通过浏览器登录", http.StatusUnauthorized)
}

func loginChallengeHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r) != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		basicChallenge(w)
	}
}

func userPasswordHash(db *sql.DB, id int64) string {
	var value string
	_ = db.QueryRow("SELECT password_hash FROM users WHERE id=?", id).Scan(&value)
	return value
}

func authenticateBasic(db *sql.DB, r *http.Request) (*User, bool) {
	username, password, ok := r.BasicAuth()
	if !ok || strings.TrimSpace(username) == "" || password == "" {
		return nil, false
	}
	username = strings.TrimSpace(username)
	user, err := getUserByUsername(db, username)
	if err != nil || user == nil || !user.Active {
		return nil, false
	}
	// Nginx 已经用自己的 htpasswd 校验弹窗密码。部署环境可再提供
	// KB_BASIC_AUTH_USERNAME/KB_BASIC_AUTH_PASSWORD，让弹窗密码与应用账户密码分离。
	edgeUsername := strings.TrimSpace(os.Getenv("KB_BASIC_AUTH_USERNAME"))
	edgePassword := os.Getenv("KB_BASIC_AUTH_PASSWORD")
	if edgeUsername != "" && edgePassword != "" {
		if subtle.ConstantTimeCompare([]byte(username), []byte(edgeUsername)) != 1 ||
			subtle.ConstantTimeCompare([]byte(password), []byte(edgePassword)) != 1 {
			return nil, false
		}
		return user, true
	}
	if !verifyPassword(password, userPasswordHash(db, user.ID)) {
		return nil, false
	}
	return user, true
}

func resetUserPassword(db *sql.DB, username, password string) error {
	user, err := getUserByUsername(db, username)
	if err != nil {
		return err
	}
	if user == nil || user.Role != "admin" {
		return errors.New("只能重置已有的管理员账户")
	}
	hashed, err := hashPassword(password)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE users SET password_hash=?, is_active=1,
		must_change_password=0, updated_at=datetime('now') WHERE id=? AND role='admin'`, hashed, user.ID)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return err
		}
		return errors.New("目标账户不存在")
	}
	if _, err := tx.Exec("DELETE FROM sessions WHERE user_id=?", user.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func logoutHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		revokeSession(db, r)
		clearAuthCookies(w)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

func accountPageHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		if user == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		tokens := listWebhookTokens(db, user.ID)
		renderRequest(w, r, "account", pageData{
			Title:         "账户 · 知识库中转站",
			WebhookTokens: tokens,
		})
	}
}

func accountPasswordHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		if user == nil {
			http.NotFound(w, r)
			return
		}
		oldPassword := r.FormValue("old_password")
		newPassword := r.FormValue("new_password")
		if !verifyPassword(oldPassword, userPasswordHash(db, user.ID)) {
			redirect(w, r, "/account", "", "当前密码不正确")
			return
		}
		if err := validatePassword(newPassword); err != nil {
			redirect(w, r, "/account", "", err.Error())
			return
		}
		hashed, err := hashPassword(newPassword)
		if err != nil {
			redirect(w, r, "/account", "", "密码保存失败")
			return
		}
		if _, err := db.Exec("UPDATE users SET password_hash=?, must_change_password=0, updated_at=datetime('now') WHERE id=?", hashed, user.ID); err != nil {
			redirect(w, r, "/account", "", "密码保存失败")
			return
		}
		revokeUserSessions(db, user.ID)
		if err := createSession(db, w, user.ID); err != nil {
			http.Error(w, "密码已更新，但会话创建失败", http.StatusInternalServerError)
			return
		}
		redirect(w, r, "/account", "密码已更新", "")
	}
}

func listWebhookTokens(db *sql.DB, userID int64) []WebhookTokenView {
	rows, err := db.Query(`SELECT id, label, created_at, last_used_at, revoked_at
		FROM webhook_tokens WHERE user_id=? ORDER BY id DESC`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []WebhookTokenView
	for rows.Next() {
		var item WebhookTokenView
		if rows.Scan(&item.ID, &item.Label, &item.CreatedAt, &item.LastUsedAt, &item.RevokedAt) == nil {
			out = append(out, item)
		}
	}
	return out
}

func accountTokenCreateHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		if user == nil {
			http.NotFound(w, r)
			return
		}
		token, err := randomToken(32)
		if err != nil {
			redirect(w, r, "/account", "", "token 生成失败")
			return
		}
		label := strings.TrimSpace(r.FormValue("label"))
		if label == "" {
			label = "SimpRead"
		}
		_, err = db.Exec("INSERT INTO webhook_tokens (user_id, token_hash, label) VALUES (?, ?, ?)", user.ID, hashBytes(token), label)
		if err != nil {
			redirect(w, r, "/account", "", "token 保存失败")
			return
		}
		tokens := listWebhookTokens(db, user.ID)
		renderRequest(w, r, "account", pageData{Title: "账户 · 知识库中转站", WebhookTokens: tokens, NewWebhookToken: token})
	}
}

func accountTokenRevokeHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		id, _ := parsePathID(r, "token_id")
		if user == nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		db.Exec("UPDATE webhook_tokens SET revoked_at=datetime('now') WHERE id=? AND user_id=?", id, user.ID)
		redirect(w, r, "/account", "token 已撤销", "")
	}
}

func parsePathID(r *http.Request, name string) (int64, error) {
	return parseInt64(r.PathValue(name))
}

func parseInt64(value string) (int64, error) {
	var id int64
	_, err := fmt.Sscan(value, &id)
	return id, err
}

func requireAdmin(r *http.Request, w http.ResponseWriter) bool {
	user := currentUser(r)
	if user == nil {
		http.Error(w, "未登录", http.StatusUnauthorized)
		return false
	}
	if user.Role != "admin" {
		http.Error(w, "无权访问", http.StatusForbidden)
		return false
	}
	return true
}

func authMiddleware(db *sql.DB, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := loadAuthState(db, r)
		if state == nil {
			if user, ok := authenticateBasic(db, r); ok {
				var err error
				state, err = createSessionForUser(db, w, user)
				if err != nil {
					http.Error(w, "登录会话创建失败", http.StatusInternalServerError)
					return
				}
				db.Exec("UPDATE users SET last_login_at=datetime('now'), updated_at=datetime('now') WHERE id=?", user.ID)
			}
		}
		ctx := context.WithValue(r.Context(), authStateKey, state)
		r = r.WithContext(ctx)
		path := r.URL.Path
		public := path == "/healthz" || path == "/sw.js" || strings.HasPrefix(path, "/static/") || path == "/ingest/simpread"
		if state == nil && !public {
			if strings.HasPrefix(path, "/api/") {
				w.Header().Set("WWW-Authenticate", `Basic realm="Knowledge Relay", charset="UTF-8"`)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"ok":false,"error":"未登录"}`)
				return
			}
			basicChallenge(w)
			return
		}
		if state != nil && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && path != "/ingest/simpread" {
			if !csrfValid(r) {
				http.Error(w, "CSRF 校验失败", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
func legacyIngestUser(db *sql.DB, r *http.Request) (*User, bool) {
	legacyKey := strings.TrimSpace(os.Getenv("KB_LEGACY_INGEST_KEY"))
	provided := strings.TrimSpace(r.Header.Get("X-Ingest-Key"))
	if legacyKey == "" || provided == "" || subtle.ConstantTimeCompare([]byte(legacyKey), []byte(provided)) != 1 {
		return nil, false
	}
	username := strings.TrimSpace(os.Getenv("KB_LEGACY_INGEST_USER"))
	if username == "" {
		return nil, false
	}
	user, err := getUserByUsername(db, username)
	if err != nil || user == nil || !user.Active {
		return nil, false
	}
	return user, true
}

func webhookUser(db *sql.DB, r *http.Request) (*User, bool) {
	token := strings.TrimSpace(r.Header.Get("X-Ingest-Key"))
	if token == "" {
		return nil, false
	}
	var user User
	var tokenID int64
	err := db.QueryRow(`SELECT t.id, u.id, u.username, u.role, u.is_active, u.must_change_password,
		u.created_at, u.updated_at, u.last_login_at
		FROM webhook_tokens t JOIN users u ON u.id=t.user_id
		WHERE t.token_hash=? AND t.revoked_at IS NULL AND u.is_active=1`, hashBytes(token)).
		Scan(&tokenID, &user.ID, &user.Username, &user.Role, &user.Active, &user.MustChangePassword,
			&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt)
	if err != nil {
		return nil, false
	}
	db.Exec("UPDATE webhook_tokens SET last_used_at=datetime('now') WHERE id=?", tokenID)
	return &user, true
}
