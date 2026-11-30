package kernel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// B-08: resolveGitHub 入口必须校验面板下发的 Repo/Tag 格式，
// 未校验即拼进 API URL 会让畸形值改写请求路径/查询。
// 合法 tag（如 v1.14.4-flmx1、26.11.9）必须放行。

func TestB08ValidateGitHubRelease(t *testing.T) {
	cases := []struct {
		name    string
		g       *GitHubRelease
		wantErr bool
	}{
		{"valid repo latest", &GitHubRelease{Repo: "SagerNet/sing-box"}, false},
		{"valid repo + flmx tag", &GitHubRelease{Repo: "yhfc1775-maker/ovo", Tag: "v1.14.4-flmx1"}, false},
		{"valid repo + plain version tag", &GitHubRelease{Repo: "XTLS/Xray-core", Tag: "26.11.9"}, false},
		{"valid repo + tag with plus", &GitHubRelease{Repo: "a/b", Tag: "v1.2.3+build.1"}, false},
		{"nil release", nil, true},
		{"empty repo", &GitHubRelease{Repo: ""}, true},
		{"repo without slash", &GitHubRelease{Repo: "sing-box"}, true},
		{"repo with extra slash", &GitHubRelease{Repo: "a/b/c"}, true},
		{"repo path traversal", &GitHubRelease{Repo: "../etc/passwd"}, true},
		{"repo with query", &GitHubRelease{Repo: "a/b?x=1"}, true},
		{"repo with space", &GitHubRelease{Repo: "a/b c"}, true},
		{"tag path traversal", &GitHubRelease{Repo: "a/b", Tag: "../../etc"}, true},
		{"tag with slash", &GitHubRelease{Repo: "a/b", Tag: "v1/2"}, true},
		{"tag with query", &GitHubRelease{Repo: "a/b", Tag: "v1?x=1"}, true},
		{"tag with space", &GitHubRelease{Repo: "a/b", Tag: "v1 2"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateGitHubRelease(tc.g)
			if tc.wantErr && err == nil {
				t.Fatalf("validateGitHubRelease(%+v) = nil, want error", tc.g)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateGitHubRelease(%+v) = %v, want nil", tc.g, err)
			}
		})
	}
}

// 非法 Repo/Tag 必须在任何网络请求之前就被拒绝。
func TestB08ResolveGitHubRejectsInvalidRepoWithoutNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	old := githubAPIBase
	githubAPIBase = srv.URL
	defer func() { githubAPIBase = old }()

	for _, g := range []*GitHubRelease{
		{Repo: "../x/y", Asset: "a-{VERSION}-{ARCH}.tar.gz"},
		{Repo: "SagerNet/sing-box", Tag: "v1/../../x", Asset: "a-{VERSION}-{ARCH}.tar.gz"},
	} {
		_, _, err := resolveGitHub(context.Background(), g, "amd64", nil)
		if err == nil || !strings.Contains(err.Error(), "invalid GitHub") {
			t.Fatalf("resolveGitHub(%+v) err = %v, want invalid GitHub error", g, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid Repo/Tag must be rejected before any HTTP request, got %d hits", hits.Load())
	}
}
