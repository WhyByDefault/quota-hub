package admin

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

func TestExportMinimalProfile(t *testing.T) {
	c, active, _ := profileFixture(t)
	_, aliases, disabled, _ := previewFixture(t, c, active, c.store.Snapshot(), modelProfileRequest{Profile: "minimal"})
	c.store.Mutate(func(data *state.State) {
		data.ModelAliases, data.DisabledModels = aliases, disabled
	})
	c.ReloadFromState(c.store.Snapshot())
	service := New(stubDeps{manager: c, store: c.store}, c.registry, nil, nil)
	var entries []core.HostAuth
	for vendor, enabled := range active {
		if enabled {
			entries = append(entries, core.HostAuth{Provider: core.ProviderKey, Name: vendor + ".json", AuthIndex: vendor})
		}
	}
	hostbridge.Configure(func(_ string, method string, payload any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.Marshal(entries)
		case pluginabi.MethodHostAuthGet:
			vendor := payload.(pluginapi.HostAuthGetRequest).AuthIndex
			raw, _ := json.Marshal(map[string]string{"vendor": vendor, "label": "synthetic-secret-label"})
			return json.Marshal(pluginapi.HostAuthGetResponse{JSON: raw})
		default:
			t.Fatalf("导出触发了意外宿主调用：%s", method)
			return nil, nil
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	response := service.handleClientExport(pluginapi.ManagementRequest{})
	if response.StatusCode != 200 || strings.Contains(string(response.Body), "synthetic-secret-label") {
		t.Fatal("导出响应失败或包含凭证数据")
	}
	var export clientExport
	if err := json.Unmarshal(response.Body, &export); err != nil {
		t.Fatal(err)
	}
	want := []string{"ds-v4.1-flash", "glm-5.3-flash", "hy4flash-free", "minimax-m4", "qwen4-max"}
	if !slices.Equal(export.Models, want) || len(export.Clients) != 4 {
		t.Fatalf("导出模型 = %v，客户端数 = %d", export.Models, len(export.Clients))
	}
	var conf struct {
		Providers map[string]struct {
			Package  string
			Env      []string
			Settings map[string]string
			Models   map[string]map[string]string
		}
	}
	if err := json.Unmarshal([]byte(export.Clients[0].Content), &conf); err != nil {
		t.Fatal(err)
	}
	provider := conf.Providers["quota-hub"]
	if provider.Package != "@opencode/ai/providers/openai-compatible" || !slices.Equal(provider.Env, []string{"CPA_API_KEY"}) || provider.Settings["baseURL"] != clientBaseURL || !slices.Equal(slices.Sorted(maps.Keys(provider.Models)), want) {
		t.Fatalf("OpenCode 配置错误：%+v", provider)
	}
	cherry := export.Clients[1].Content
	if !strings.Contains(cherry, clientBaseURL) || !strings.Contains(cherry, clientKeyPlaceholder) || !strings.HasSuffix(cherry, strings.Join(want, "\n")) {
		t.Fatalf("Cherry Studio 字段错误：%s", cherry)
	}
	var ccConfig struct {
		Provider map[string]struct {
			NPM     string
			Options map[string]string
			Models  map[string]map[string]string
		}
	}
	if err := json.Unmarshal([]byte(export.Clients[2].Content), &ccConfig); err != nil {
		t.Fatal(err)
	}
	ccProvider := ccConfig.Provider["quota-hub"]
	if ccProvider.NPM != "@ai-sdk/openai-compatible" || ccProvider.Options["baseURL"] != clientBaseURL ||
		ccProvider.Options["apiKey"] != clientKeyPlaceholder || !slices.Equal(slices.Sorted(maps.Keys(ccProvider.Models)), want) {
		t.Fatalf("CC Switch 配置错误：%+v", ccProvider)
	}
	parsed, err := url.Parse(export.Clients[3].Content)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if parsed.Scheme != "magpie" || parsed.Host != "import" || q.Get("chat") != clientBaseURL || q.Get("models") != strings.Join(want, ",") || q.Has("key") {
		t.Fatalf("Magpie 导入链接错误：%s", parsed)
	}
	unsafe := buildClientExport([]string{"{file:/fixture}", "a,b"})
	if len(unsafe.Clients) != 0 || unsafe.SkippedModelCount != 2 {
		t.Fatal("会被客户端解释的别名不能进入配置片段")
	}
	empty := buildClientExport(nil)
	if empty.Models == nil || len(empty.Models) != 0 || empty.Clients == nil || len(empty.Clients) != 0 {
		t.Fatalf("空导出异常：%+v", empty)
	}
}

func TestDoctorModelChecks(t *testing.T) {
	c, active, models := profileFixture(t)
	models[2].Credits = "3X"
	models[3].Credits = ""
	c.LoadCachedState(models)
	c.store.Mutate(func(data *state.State) {
		data.Models = append(models, core.CachedModel{VendorID: "unknown-vendor", ID: "orphan"})
		data.ModelAliases = map[string]string{
			"workbuddycn:DeepSeek-V4.1-Flash": "mixed",
			"codearts:deepseek-v4.1-flash":    "mixed",
			"traecn:deepseek-v4.1-flash":      "MIXED",
			"workbuddycn:unknown":             "missing",
			"qodercn:auto":                    "inactive",
			"workbuddycn:gpt-5.5":             "disabled",
		}
		data.DisabledModels = []string{"workbuddycn:gpt-5.5", "workbuddycn:old"}
	})
	c.ReloadFromState(c.store.Snapshot())
	report := doctorReport{}
	service := New(stubDeps{manager: c}, c.registry, nil, nil)
	pools := service.diagnosticPools(active, &report)
	report.checkPools(pools)
	codes := issueCounts(report)
	for code, count := range map[string]int{"alias_target_inactive": 3, "pool_image_mismatch": 1, "pool_rate_mismatch": 1, "pool_rate_unknown": 1, "disabled_model_missing": 1, "cached_model_invalid": 1} {
		if codes[code] != count {
			t.Errorf("%s = %d，期望 %d", code, codes[code], count)
		}
	}
	report.Issues = nil
	report.checkPools(map[string][]core.CachedModel{"healthy": {{Credits: "1X", SupportsImages: true}, {Credits: "1.01X", SupportsImages: true}}, "unknown": {{}, {}}})
	if len(report.Issues) != 0 {
		t.Fatalf("兼容池被误报：%v", report.Issues)
	}
}

type doctorTestVendor struct{ fakeVendor }

func (v *doctorTestVendor) Parse(raw []byte, _ string) (*core.Credential, error) {
	var data struct {
		Expiry int64 `json:"expiry"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return &core.Credential{VendorID: v.ID(), ExpiresAt: data.Expiry}, nil
}

func TestDoctorCredentialsAndReadOnly(t *testing.T) {
	deps := newStubDeps(t)
	if err := deps.registry.Register(&doctorTestVendor{fakeVendor{Meta: core.Meta{VendorID: "workbuddycn", VendorRegion: "cn"}}}); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(t.TempDir(), "auth")
	if err := os.Mkdir(authDir, 0755); err != nil {
		t.Fatal(err)
	}
	const secret = "fake-sensitive-fixture-1633"
	now := time.Unix(1800000000, 0)
	entries := []core.HostAuth{}
	before := map[string]struct {
		content string
		mtime   time.Time
	}{}
	add := func(name, content string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(authDir, name)
		entries = append(entries, core.HostAuth{Provider: core.ProviderKey, Name: name, Label: secret, ID: name, AuthIndex: secret, Path: path})
		if mode == 0 {
			return
		}
		writeDoctorFile(t, path, content, mode)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = struct {
			content string
			mtime   time.Time
		}{content, info.ModTime()}
	}
	add(secret+".json", `{"vendor":"workbuddycn","expiry":1799999000}`, 0644)
	add("soon.json", `{"vendor":"workbuddycn","expiry":1800000100}`, 0600)
	add("healthy.json", `{"vendor":"workbuddycn","expiry":1810000000}`, 0600)
	add("invalid.json", "broken "+secret, 0600)
	add("unreadable.json", "hidden", 0200)
	add("missing.json", "", 0)
	stateFile := filepath.Join(deps.cfg.StateDir, StateFileName)
	corrupt := "broken state " + secret
	writeDoctorFile(t, stateFile, corrupt, 0600)
	stateBefore, err := os.Stat(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		if method == pluginabi.MethodHostAuthList {
			return json.Marshal(entries)
		}
		if method != pluginabi.MethodHostAuthGet {
			t.Fatalf("意外宿主写入调用：%s", method)
		}
		return nil, errors.New(secret)
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	service := newServiceWithDeps(t, deps)
	report := doctorReport{TokenExpiryDays: 7}
	service.inspectCredentials(context.Background(), "", authDir, now, &report)
	report.checkState(deps.cfg.StateDir)
	report.summarize()
	got := issueCounts(report)
	for _, code := range []string{"credential_permissions", "credential_dir_permissions", "credential_missing", "credential_invalid", "credential_unreadable", "state_invalid", "token_expiring", "token_expired"} {
		if got[code] != 1 {
			t.Errorf("%s = %d，期望 1", code, got[code])
		}
	}
	response := service.handleDoctor(pluginapi.ManagementRequest{})
	if response.StatusCode != 200 || strings.Contains(string(response.Body), secret) || strings.Contains(report.Summary, secret) {
		t.Fatal("体检响应泄露了凭证、路径或错误细节")
	}
	before[stateFile] = struct {
		content string
		mtime   time.Time
	}{corrupt, stateBefore.ModTime()}
	for path, snapshot := range before {
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().Equal(snapshot.mtime) {
			t.Fatal("体检改动了文件的 mtime")
		}
		if info.Mode().Perm()&0400 == 0 {
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
		}
		content, err := os.ReadFile(path)
		if err != nil || string(content) != snapshot.content {
			t.Fatal("体检改动了文件内容")
		}
	}
}

func TestDoctorConfigPlaceholders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeDoctorFile(t, path, "management:\n  secret-key: CHANGE_ME_MANAGEMENT_KEY\naccess:\n  api-keys:\n    - your-api-key-1\n    - ''\n    - synthetic-configured-key\noauth:\n  auth-dir: ./auth\n", 0600)
	report := doctorReport{}
	if path := report.checkConfig(path, map[string]string{"notify_smtp_password": "CHANGE_ME_SMTP_PASSWORD"}); path != "./auth" || issueCounts(report)["config_key_placeholder"] != 4 {
		t.Fatalf("配置检查：路径 %q，问题 %+v", path, report.Issues)
	}
	writeDoctorFile(t, path, "management:\n  secret-key: synthetic-configured-management\naccess:\n  api-keys: [synthetic-configured-key]\n", 0600)
	report.Issues = nil
	report.checkConfig(path, nil)
	if len(report.Issues) != 0 {
		t.Fatalf("有效配置被误报：%+v", report.Issues)
	}
}

func issueCounts(report doctorReport) map[string]int {
	out := map[string]int{}
	for _, issue := range report.Issues {
		out[issue.Code]++
	}
	return out
}

func writeDoctorFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorCredentialListFailureDoesNotReportEmpty(t *testing.T) {
	service := newService(t)
	const rawError = "synthetic-sensitive-host-error"
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostAuthList {
			t.Fatalf("意外宿主调用：%s", method)
		}
		return json.RawMessage("[]"), errors.New(rawError)
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })

	report := doctorReport{}
	active := service.inspectCredentials(context.Background(), "", "", time.Now(), &report)
	report.summarize()
	if len(active) != 0 || len(report.Issues) != 1 || report.Issues[0].Code != "credential_list_unavailable" ||
		strings.Contains(report.Summary, "credentials_empty") || strings.Contains(report.Summary, rawError) {
		t.Fatalf("读取失败时应只报告脱敏后的清单不可用：%+v", report.Issues)
	}
}
