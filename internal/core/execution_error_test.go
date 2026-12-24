package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestExecutionDiagnosticPreservesOriginAndHostHandling(t *testing.T) {
	for _, tt := range []struct {
		name, action       string
		err                error
		upstreamCode       string
		origin, hostStatus int
		retry              bool
	}{
		{"401", "reauthenticate", &Failure{Kind: FailureKindCredential, Status: 401}, "", 401, 401, false},
		{"400", "check_request", &Failure{Kind: FailureKindClient, Status: 400, Code: "synthetic-private-code", Msg: "synthetic-private-body"}, "", 400, 400, false},
		{"400 模型权限", "disable_model", &Failure{Kind: FailureKindModelBlocked, Status: 400, Code: "3006"}, "3006", 400, 400, true},
		{"429", "wait_cooldown", &Failure{Kind: FailureKindSoftRate, Status: 429}, "", 429, 429, true},
		{"SSE 4011", "wait_cooldown", &Failure{Kind: FailureKindRateLimit, Status: 200, Code: "4011"}, "4011", 200, 429, true},
		{"SSE 1005", "quota_exhausted", &Failure{Kind: FailureKindHardCredit, Status: 200, Code: "1005"}, "1005", 200, 402, true},
		{"状态转换", "quota_exhausted", &Failure{Kind: FailureKindHardCredit, Status: 402, HostStatus: 429, Code: "14018"}, "14018", 402, 429, true},
		{"传输错误带状态", "wait_cooldown", fmt.Errorf(`host.http.do_stream: Post "https://synthetic-private-host.test": Too Many Requests`), "", 429, 429, true},
		{"传输错误无状态", "retry_later", fmt.Errorf(`Post "https://synthetic-private-host.test": unexpected EOF`), "", 0, 502, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			diagnostic, host := DiagnoseExecutionError(tt.err)
			if diagnostic.Action != tt.action || host.HTTPStatus != tt.hostStatus || host.Retryable != tt.retry {
				t.Fatalf("诊断动作或宿主处置不符：%+v %+v", diagnostic, host)
			}
			if (diagnostic.UpstreamStatus == nil) != (tt.origin == 0) ||
				(diagnostic.UpstreamStatus != nil && *diagnostic.UpstreamStatus != tt.origin) {
				t.Fatal("上游 HTTP 状态与宿主处置状态混淆")
			}
			if (diagnostic.BusinessCode == nil) != (tt.upstreamCode == "") ||
				(diagnostic.BusinessCode != nil && *diagnostic.BusinessCode != tt.upstreamCode) {
				t.Fatal("业务码缺失或包含未经批准的原值")
			}
			body, _ := json.Marshal(diagnostic)
			if tt.upstreamCode == "" && !strings.Contains(string(body), `"upstream_code":null`) {
				t.Fatal("未知业务码应序列化为 null")
			}
			if strings.Contains(host.Message+string(body), "synthetic-private") {
				t.Fatal("对外信息包含上游原文")
			}
		})
	}
}

func TestOpenAIExecutionErrorDetectsEmbeddedError(t *testing.T) {
	for _, payload := range []string{
		`{"error":{"message":"synthetic-private-body","code":"model_not_found"},"choices":[]}`,
		`{"\u0065rror":{"message":"synthetic-private-body","code":"model_not_found"}}`,
	} {
		failure := OpenAIExecutionError([]byte(payload))
		if failure == nil || failure.Kind != FailureKindModelBlocked || failure.Code != "model_not_found" ||
			strings.Contains(failure.Error(), "synthetic-private") {
			t.Fatal("模型错误信封未被安全分类")
		}
	}
	for _, payload := range []string{
		`{"error":null,"choices":[]}`,
		`{"choices":[{"delta":{"content":"error"}}]}`,
	} {
		if OpenAIExecutionError([]byte(payload)) != nil {
			t.Fatal("成功响应被误判为错误")
		}
	}
}
