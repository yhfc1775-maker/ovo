package handler

// EF-NEW-12（EF-b lane）契约测试：4 处修复点必须按错误类型／
// 结构化输出路由，不再按文案子串路由。每个测试都含一个「文案
// 诱饵」：错误文本恰好带旧匹配串，但路由必须走另一边。

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

// —— 1. dockerVolumeFileExists：ls 失败时 stderr 含旧版
// "no such volume" 文案也不得误判为「卷确定不存在」——只认
// 退出码＋结构化输出，失败即探针通道失败、fail-closed。

const fakeDockerVolumeLsDiesNoSuchVolume = `#!/bin/sh
case "$*" in
  *"test -f /ovo-volume-probe/gost.db"*) exit 1 ;;
  *"{{.Id}}"*) echo "container-id"; exit 0 ;;
  *"{{.Image}}"*) echo "sha256:backend"; exit 0 ;;
  *"/app/data"*) echo "ovo-sqlite-data"; exit 0 ;;
  *"com.docker.compose.project"*) echo "ovo-panel"; exit 0 ;;
  *"NetworkSettings.Networks"*) echo "gost-network"; exit 0 ;;
  "ps -a"*) exit 0 ;;
  "volume ls"*) echo "Error response from daemon: get sqlite_data: no such volume" >&2; exit 1 ;;
  "volume inspect"*) exit 0 ;;
esac
exit 0
`

func TestEFNew12VolumeLsFailureWithNoSuchVolumeTextIsProbeFailure(t *testing.T) {
	writeFakeDocker(t, fakeDockerVolumeLsDiesNoSuchVolume)
	dir, envPath, original := writeAccidentEnv(t)
	executor := &systemUpgradeExecutor{deployDir: dir, backendContainer: "ovo-panel-backend"}
	_, _, err := executor.pinLegacyResourceNames(context.Background())
	if !errors.Is(err, errAccidentProbeFailed) {
		t.Fatalf("err = %v, want errAccidentProbeFailed (ls failed; its stderr text must not decide)", err)
	}
	data, readErr := os.ReadFile(envPath)
	if readErr != nil {
		t.Fatalf("ReadFile(.env) error = %v", readErr)
	}
	if string(data) != original {
		t.Fatalf("probe-failure gate must not touch .env, got %q", data)
	}
}

// —— 2. recordNftCollectFailure：WS/SSH 归因按 nftWsReadError
// 类型判，不再按 "agent nft 计数读取失败：" 前缀判。

func TestEFNew12NftPrefixTextNoLongerRoutesToWs(t *testing.T) {
	r, h := openCollectHealthRepo(t)
	createCollectHealthNode(t, r, 1, "nftables", "203.0.113.1")

	// 文案诱饵：普通错误文本恰好带旧前缀，必须算 SSH 路。
	h.recordNftCollectFailure(1, errors.New(nftWsReadErrorPrefix+"bogus"))
	node := collectHealthOf(t, r, 1)
	if node.NftCollectWsFailCount != 0 || node.NftCollectSshFailCount != 1 {
		t.Fatalf("prefix-text error: ssh=%d ws=%d, want ssh=1 ws=0", node.NftCollectSshFailCount, node.NftCollectWsFailCount)
	}
	// 包了一层的类型化错误仍算 WS 路，且 LastError 文案里保持旧前缀文本
	//（整条包起来的错误原文，含外层 "wrap: "）。
	h.recordNftCollectFailure(1, fmt.Errorf("wrap: %w", newNftWsReadError("boom")))
	node = collectHealthOf(t, r, 1)
	if node.NftCollectWsFailCount != 1 || node.NftCollectSshFailCount != 1 {
		t.Fatalf("wrapped typed error: ssh=%d ws=%d, want ssh=1 ws=1", node.NftCollectSshFailCount, node.NftCollectWsFailCount)
	}
	if !strings.Contains(node.NftCollectLastError, nftWsReadErrorPrefix+"boom") {
		t.Fatalf("LastError = %q, want the old prefix text kept verbatim", node.NftCollectLastError)
	}
}

// —— 3. isNotifyValidationError：按 notifyValidationError 类型
// 判，不再按 "通知地址" 前缀判。

func TestEFNew12NotifyValidationErrorIsTyped(t *testing.T) {
	if !isNotifyValidationError(newNotifyValidationError("通知地址无效")) {
		t.Fatal("typed validation error must pass")
	}
	if !isNotifyValidationError(fmt.Errorf("Post: %w", newNotifyValidationError("通知地址无效"))) {
		t.Fatal("wrapped typed validation error must pass")
	}
	if !isNotifyValidationErrorInChain(&url.Error{Op: "Post", URL: "https://example.invalid/botTOKEN/sendMessage", Err: newNotifyValidationError("通知地址无效")}) {
		t.Fatal("typed validation error inside a url.Error chain (CheckRedirect shape) must pass")
	}
	// 文案诱饵：仅文本带前缀的普通错误不再透出。
	if isNotifyValidationError(errors.New("通知地址无效")) {
		t.Fatal("plain prefix-text error must not pass as a validation error")
	}
	if isNotifyValidationError(errors.New("通知地址指向云元数据服务，已拒绝")) {
		t.Fatal("plain prefix-text error must not pass as a validation error")
	}
	if err := validateNotifyURL("ftp://example.com/hook"); err == nil || !isNotifyValidationError(err) {
		t.Fatalf("validateNotifyURL(ftp) err = %v, want a typed validation error", err)
	}
}

// —— 4. templateRefreshUserMessage：按 templateDownloadError /
// templateValidationError 类型判，不再按 "下载模板失败" 前缀判。

func TestEFNew12TemplateRefreshUserMessageIsTyped(t *testing.T) {
	if got := templateRefreshUserMessage(&templateDownloadError{err: errors.New("boom")}); got != "下载模板失败，请检查模板地址与网络后重试" {
		t.Fatalf("download error: got %q", got)
	}
	if got := templateRefreshUserMessage(fmt.Errorf("wrap: %w", &templateDownloadError{err: errors.New("boom")})); got != "下载模板失败，请检查模板地址与网络后重试" {
		t.Fatalf("wrapped download error: got %q", got)
	}
	if got := templateRefreshUserMessage(&templateValidationError{err: errors.New("boom")}); got != "模板校验失败，请检查模板内容后重试" {
		t.Fatalf("validation error: got %q", got)
	}
	// 文案诱饵：仅文本带旧前缀的普通错误不再走下载分支。
	if got := templateRefreshUserMessage(errors.New("下载模板失败：boom")); got != "模板校验失败，请检查模板内容后重试" {
		t.Fatalf("prefix-text error routed to download branch: %q", got)
	}
	if got := templateRefreshUserMessage(errTemplateDeleted); got != "模板已被删除" {
		t.Fatalf("deleted template: got %q", got)
	}
	// 文案诱饵（EF-R4）：仅文本与旧文案逐字相同的普通错误不再走
	// 删除分支——删除改走 errTemplateDeleted 哨兵判型，文本相等
	// 不再分类。
	if got := templateRefreshUserMessage(errText("模板已被删除")); got != "模板校验失败，请检查模板内容后重试" {
		t.Fatalf("deleted-text bait routed to deleted branch: %q", got)
	}
}
