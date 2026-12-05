package handler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// B3-NEW-01：面板自升级整份覆写 compose 时，backend 的 dns /
// dns_search 不得被冲掉——存量显式值优先搬入（094 的手工绕过），
// 两侧皆无 dns 时注入标准公网 DNS [8.8.8.8, 1.1.1.1]。缺 dns 时
// 新后端容器走 Docker 内嵌 DNS 转 systemd-resolved 存根失败，
// “检查更新”与下次升级下载直接失败，且每升一次级复发一次。

const b3ComposeCandidateNoDNS = `services:
  backend:
    image: example/backend:1.9.3
    environment:
      DB_TYPE: sqlite
      SERVER_ADDR: :6365
  frontend:
    image: example/frontend:1.9.3
networks:
  gost-network:
    name: gost-network
`

const b3ComposeExistingNoDNS = `services:
  backend:
    image: example/backend:1.9.2
    environment:
      DB_TYPE: sqlite
      SERVER_ADDR: :6365
  frontend:
    image: example/frontend:1.9.2
networks:
  gost-network:
    name: gost-network
`

// b3DNSValues 解析 compose 并回读 backend 的 dns / dns_search
// （流式、块列表、标量三种形态都认），返回（dns, 有 dns,
// dns_search, 有 dns_search）。
func b3DNSValues(t *testing.T, compose []byte) (dns []string, hasDNS bool, search []string, hasSearch bool) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(compose, &doc); err != nil {
		t.Fatalf("compose must stay valid YAML: %v\n%s", err, compose)
	}
	backend := composeBackendService(&doc)
	if backend == nil {
		return nil, false, nil, false
	}
	if v := yamlMappingChild(backend, "dns"); v != nil {
		hasDNS = true
		if v.Kind == yaml.SequenceNode {
			for _, item := range v.Content {
				dns = append(dns, item.Value)
			}
		} else {
			dns = []string{v.Value}
		}
	}
	if v := yamlMappingChild(backend, "dns_search"); v != nil {
		hasSearch = true
		if v.Kind == yaml.SequenceNode {
			for _, item := range v.Content {
				search = append(search, item.Value)
			}
		} else {
			search = []string{v.Value}
		}
	}
	return dns, hasDNS, search, hasSearch
}

func b3DNSJoin(values []string) string { return strings.Join(values, ",") }

func TestB3New01PreserveInjectsDefaultWhenBothMissing(t *testing.T) {
	out := preserveComposeDNS([]byte(b3ComposeExistingNoDNS), []byte(b3ComposeCandidateNoDNS))
	dns, ok, _, hasSearch := b3DNSValues(t, out)
	if !ok {
		t.Fatalf("dns must be injected when both sides lack it:\n%s", out)
	}
	if b3DNSJoin(dns) != "8.8.8.8,1.1.1.1" {
		t.Fatalf("injected dns = %q, want 8.8.8.8,1.1.1.1:\n%s", b3DNSJoin(dns), out)
	}
	if hasSearch {
		t.Fatalf("dns_search has no default and must not be invented:\n%s", out)
	}
	if !strings.Contains(string(out), "example/backend:1.9.3") {
		t.Fatalf("candidate content must be kept:\n%s", out)
	}
}

func TestB3New01PreserveKeepsCandidateDNSUntouched(t *testing.T) {
	candidate := strings.Replace(b3ComposeCandidateNoDNS,
		"      SERVER_ADDR: :6365\n",
		"      SERVER_ADDR: :6365\n    dns: [8.8.8.8, 1.1.1.1]\n", 1)
	out := preserveComposeDNS([]byte(b3ComposeExistingNoDNS), []byte(candidate))
	if string(out) != candidate {
		t.Fatalf("candidate already carrying dns must pass through byte-identical:\n%s", out)
	}
}

func TestB3New01PreserveCarriesExistingCustomDNSAndSearch(t *testing.T) {
	existing := strings.Replace(b3ComposeExistingNoDNS,
		"      SERVER_ADDR: :6365\n",
		"      SERVER_ADDR: :6365\n    dns: [223.5.5.5]\n    dns_search:\n      - example.internal\n", 1)
	out := preserveComposeDNS([]byte(existing), []byte(b3ComposeCandidateNoDNS))
	dns, ok, search, hasSearch := b3DNSValues(t, out)
	if !ok || b3DNSJoin(dns) != "223.5.5.5" {
		t.Fatalf("existing custom dns must be carried over, got %q (present=%v):\n%s", b3DNSJoin(dns), ok, out)
	}
	if !hasSearch || b3DNSJoin(search) != "example.internal" {
		t.Fatalf("existing dns_search must be carried over, got %q (present=%v):\n%s", b3DNSJoin(search), hasSearch, out)
	}
}

func TestB3New01PreserveCarriesExistingBlockFormDNS(t *testing.T) {
	existing := strings.Replace(b3ComposeExistingNoDNS,
		"      SERVER_ADDR: :6365\n",
		"      SERVER_ADDR: :6365\n    dns:\n      - 8.8.8.8\n      - 1.1.1.1\n", 1)
	out := preserveComposeDNS([]byte(existing), []byte(b3ComposeCandidateNoDNS))
	dns, ok, _, _ := b3DNSValues(t, out)
	if !ok || b3DNSJoin(dns) != "8.8.8.8,1.1.1.1" {
		t.Fatalf("existing block-form dns must be carried over, got %q (present=%v):\n%s", b3DNSJoin(dns), ok, out)
	}
}

func TestB3New01PreserveDegenerateInputsPassThrough(t *testing.T) {
	if out := preserveComposeDNS(nil, []byte("services: {}\n")); string(out) != "services: {}\n" {
		t.Fatalf("candidate without a backend service must pass through, got:\n%s", out)
	}
	if out := preserveComposeDNS(nil, []byte("::: not yaml :::\n")); string(out) != "::: not yaml :::\n" {
		t.Fatalf("unparseable candidate must pass through, got:\n%s", out)
	}
	if out := preserveComposeDNS([]byte("::: not yaml :::\n"), []byte(b3ComposeCandidateNoDNS)); string(out) == b3ComposeCandidateNoDNS {
		t.Fatalf("unparseable existing must be treated as no existing (default dns injected), got unchanged candidate:\n%s", out)
	} else {
		dns, ok, _, _ := b3DNSValues(t, out)
		if !ok || b3DNSJoin(dns) != "8.8.8.8,1.1.1.1" {
			t.Fatalf("unparseable existing must fall back to the default dns, got %q (present=%v):\n%s", b3DNSJoin(dns), ok, out)
		}
	}
}

func TestB3New01ReplaceComposeKeepsExistingCustomDNS(t *testing.T) {
	existing := strings.Replace(b3ComposeExistingNoDNS,
		"      SERVER_ADDR: :6365\n",
		"      SERVER_ADDR: :6365\n    dns: [223.5.5.5]\n", 1)
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed existing compose: %v", err)
	}
	exec := &systemUpgradeExecutor{deployDir: dir}
	if err := exec.replaceCompose(path, []byte(b3ComposeCandidateNoDNS)); err != nil {
		t.Fatalf("replaceCompose: %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written compose: %v", err)
	}
	dns, ok, _, _ := b3DNSValues(t, written)
	if !ok || b3DNSJoin(dns) != "223.5.5.5" {
		t.Fatalf("written compose must keep the existing custom dns, got %q (present=%v):\n%s", b3DNSJoin(dns), ok, written)
	}
	if !strings.Contains(string(written), "example/backend:1.9.3") {
		t.Fatalf("written compose must be the candidate otherwise:\n%s", written)
	}
}

func TestB3New01ReplaceComposeInjectsDefaultDNS(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(path, []byte(b3ComposeExistingNoDNS), 0o644); err != nil {
		t.Fatalf("seed existing compose: %v", err)
	}
	exec := &systemUpgradeExecutor{deployDir: dir}
	if err := exec.replaceCompose(path, []byte(b3ComposeCandidateNoDNS)); err != nil {
		t.Fatalf("replaceCompose: %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written compose: %v", err)
	}
	dns, ok, _, _ := b3DNSValues(t, written)
	if !ok || b3DNSJoin(dns) != "8.8.8.8,1.1.1.1" {
		t.Fatalf("written compose must carry the default dns, got %q (present=%v):\n%s", b3DNSJoin(dns), ok, written)
	}
}
