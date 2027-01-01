package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"forest/go-api/internal/config"
	"forest/go-api/internal/passport"

	"github.com/DATA-DOG/go-sqlmock"
	"golang.org/x/crypto/bcrypt"
)

// Exercise both the actual login service and the translated JSON read by the themes.
func TestPassportLoginErrorResponses(t *testing.T) {
	const email = "user@example.com"
	const valid = `{"email":"user@example.com","password":"password123"}`
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	userRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "email", "password", "password_algo", "password_salt", "token", "is_admin", "is_staff", "banned"})
	}
	findUser := func(mock sqlmock.Sqlmock) *sqlmock.ExpectedQuery {
		return mock.ExpectQuery(`SELECT id, email, password, .* FROM v2_user WHERE LOWER`).WithArgs(email)
	}
	const limitKey = "PASSWORD_ERROR_LIMIT_" + email
	expectLimit := func(mock sqlmock.Sqlmock, count string) {
		mock.ExpectQuery("SELECT v, expire_at FROM v2_runtime_kv").WithArgs(limitKey).
			WillReturnRows(sqlmock.NewRows([]string{"v", "expire_at"}).AddRow(count, 0))
	}
	for _, tc := range []struct {
		name, body string
		status     int
		message    string
		setup      func(sqlmock.Sqlmock)
	}{
		{"bad json", "{", http.StatusBadRequest, "登录请求格式错误，请检查后重试", nil},
		{"missing email", "{}", http.StatusBadRequest, "邮箱不能为空", nil},
		{"bad email", `{"email":"invalid"}`, http.StatusBadRequest, "邮箱格式错误", nil},
		{"short password", `{"email":"user@example.com","password":"short"}`, http.StatusBadRequest, "密码长度不能少于 8 位", nil},
		{"unknown email", valid, http.StatusUnauthorized, "邮箱或密码错误", func(mock sqlmock.Sqlmock) {
			expectLimit(mock, "0")
			findUser(mock).WillReturnRows(userRows())
		}},
		{"wrong password", `{"email":"user@example.com","password":"different"}`, http.StatusUnauthorized, "邮箱或密码错误", func(mock sqlmock.Sqlmock) {
			expectLimit(mock, "1")
			findUser(mock).WillReturnRows(userRows().AddRow(1, email, string(hash), nil, nil, "private", 0, 0, 0))
			mock.ExpectBegin()
			expectLimit(mock, "1")
			mock.ExpectExec("UPDATE v2_runtime_kv").WithArgs("2", sqlmock.AnyArg(), limitKey).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
		}},
		{"suspended", valid, http.StatusLocked, "您的账号已被封禁", func(mock sqlmock.Sqlmock) {
			expectLimit(mock, "0")
			findUser(mock).WillReturnRows(userRows().AddRow(1, email, string(hash), nil, nil, "private", 0, 0, 1))
		}},
		{"limited", valid, http.StatusTooManyRequests, "密码错误次数过多，请在 15 分钟后再试", func(mock sqlmock.Sqlmock) {
			expectLimit(mock, "5")
		}},
		{"database failure", valid, http.StatusInternalServerError, "系统繁忙，请稍后重试", func(mock sqlmock.Sqlmock) {
			expectLimit(mock, "0")
			findUser(mock).WillReturnError(errors.New("连接失败 private details"))
		}},
		{"unavailable", valid, http.StatusServiceUnavailable, "认证服务不可用", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			cfg := config.Config{PasswordLimitEnabled: true, PasswordLimitCount: 5, PasswordLimitExpireMin: 15}
			svc := passport.NewDBServiceWithConfig(cfg, db)
			if tc.status == http.StatusServiceUnavailable || !json.Valid([]byte(tc.body)) {
				svc = passport.NewDBServiceWithConfig(cfg, nil)
			} else {
				for _, stmt := range []string{"CREATE TABLE", "CREATE INDEX", "CREATE TABLE", "CREATE INDEX"} {
					mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
				}
			}
			if tc.setup != nil {
				tc.setup(mock)
			}
			router := NewRouter(cfg, WithPassportService(svc))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/passport/auth/login", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || len(body) != 1 || body["message"] != tc.message {
				t.Errorf("got %d %s, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.message)
			}
			if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
				t.Error("login response must not be cached")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
