package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/geoaccess"
)

func buildGeoIPMultipart(t *testing.T, fieldName string, payload []byte, extraField string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if fieldName != "" {
		part, err := w.CreateFormFile(fieldName, "GeoLite2-Country.mmdb")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if extraField != "" {
		part, err := w.CreateFormFile(extraField, "extra.mmdb")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte("extra"))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/nx-testgate/geoip/database", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func TestGeoIPDatabaseUploadBypasses2MiBLimitAndStreams(t *testing.T) {
	// 3 MiB 载荷大于全局 2 MiB 限制，应穿透 MaxBodySizeExcept 进入 GeoIP 服务校验，
	// 不会在外层被 2 MiB 限制以 "上传内容无效" 提前拦截。
	geoSvc, err := geoaccess.NewService(nil, nil, nil, nil, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatalf("NewService 失败: %v", err)
	}
	s := &Server{
		geoAccessSvc: geoSvc,
	}
	handler := middleware.MaxBodySizeExcept(2*1024*1024, "/api/v1/files/upload", "/files/upload", "/geoip/database")(
		http.HandlerFunc(s.handleGeoIPDatabaseUpload),
	)

	payload := bytes.Repeat([]byte("M"), 3*1024*1024)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, buildGeoIPMultipart(t, "database", payload, ""))

	// 载荷是伪造字节而非合法 MMDB，服务层应报 MMDB 解析失败，而不是外层 2 MiB 截断的 "上传内容无效"。
	if bytes.Contains(rec.Body.Bytes(), []byte("上传内容无效")) {
		t.Fatalf("3 MiB GeoIP 上传被全局 2 MiB 限制拦截: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 重复或未知 multipart 字段应被拒绝
	recDup := httptest.NewRecorder()
	handler.ServeHTTP(recDup, buildGeoIPMultipart(t, "database", []byte("abc"), "database"))
	if recDup.Code != http.StatusBadRequest {
		t.Fatalf("重复 database 字段应返回 400，实际 %d", recDup.Code)
	}
	recExtra := httptest.NewRecorder()
	handler.ServeHTTP(recExtra, buildGeoIPMultipart(t, "database", []byte("abc"), "other"))
	if recExtra.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应返回 400，实际 %d", recExtra.Code)
	}
}
