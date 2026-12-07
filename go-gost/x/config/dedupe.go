package config

import (
	"fmt"
	"strings"
)

// HealPersistedServices dedupes cfg.Services in place (see
// DeduplicateServices) and, when duplicates were removed, writes the healed
// config back to the persist path so the next start does not read the
// poisoned file again. It returns the removed service names; err is non-nil
// only when duplicates were removed but the re-persist failed — the
// in-memory config is healed either way, so the caller should warn, not
// abort startup (the next start will self-heal again).
func HealPersistedServices(cfg *Config) ([]string, error) {
	removed := DeduplicateServices(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateServices removes later entries in cfg.Services that repeat an
// earlier service name (names compared after trimming whitespace), keeping
// the first occurrence. It returns the removed names in removal order.
//
// R17-A: a persisted gost.json poisoned with duplicate service names makes
// the agent fail at startup (loader.Load cannot register the same name
// twice — the second copy fails at listener bind or with
// registry: duplicate object — and program.Start returns the error).
// Startup self-heal calls this before loading, and createServices relies on
// the same first-wins rule when it upserts into the live config.
//
// A nil cfg or a config without duplicates returns nil and leaves cfg
// untouched. Nil service entries are kept as-is.
func DeduplicateServices(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(cfg.Services))
	var removed []string
	kept := cfg.Services[:0]
	for _, svc := range cfg.Services {
		if svc == nil {
			kept = append(kept, svc)
			continue
		}
		name := strings.TrimSpace(svc.Name)
		if _, ok := seen[name]; ok {
			removed = append(removed, svc.Name)
			continue
		}
		seen[name] = struct{}{}
		kept = append(kept, svc)
	}
	if len(removed) == 0 {
		return nil
	}
	cfg.Services = kept
	return removed
}

// R18-F03: 启动自愈从仅 Services（R17-A）扩展到 chains / limiters /
// climiters。毒化 gost.json 里同名链/限流器各两份时，未经去重进入
// loader.Load 会在第二个同名项的 Register 处报 registry: duplicate
// object、program.Start 返回错误、agent 退出——与 R17-X-01 的服务毒化
// 同型（链/限流器无监听器 eager 绑定，故只有 duplicate object 这一支）。
// 三类落盘在同一 gost.json、同一 PersistNow 路径、同一 program.go 接线
// 点（Parse 之后、loader.Load 之前），故扩展无结构性障碍。
//
// 口径与 DeduplicateServices 一致：保留首次出现，去掉后续同名项（名按
// TrimSpace 后比较），nil 项原样保留。DeduplicateServices 保持原实现不
// 动（R17 已证稳），三类新函数共用下方的 dedupeNamed helper。
func HealPersistedChains(cfg *Config) ([]string, error) {
	removed := DeduplicateChains(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateChains removes later entries in cfg.Chains that repeat an
// earlier chain name, keeping the first occurrence. See DeduplicateServices
// for the rule; nil chain entries are kept as-is.
func DeduplicateChains(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Chains, func(ch *ChainConfig) string { return ch.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Chains = kept
	return removed
}

func HealPersistedLimiters(cfg *Config) ([]string, error) {
	removed := DeduplicateLimiters(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateLimiters removes later entries in cfg.Limiters that repeat an
// earlier limiter name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateLimiters(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Limiters, func(lim *LimiterConfig) string { return lim.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Limiters = kept
	return removed
}

func HealPersistedCLimiters(cfg *Config) ([]string, error) {
	removed := DeduplicateCLimiters(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateCLimiters removes later entries in cfg.CLimiters that repeat
// an earlier conn limiter name, keeping the first occurrence. Nil entries
// are kept as-is.
func DeduplicateCLimiters(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.CLimiters, func(lim *LimiterConfig) string { return lim.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.CLimiters = kept
	return removed
}

// R18-INT（集成裁定）：RLimiters 同样进自愈。x/socket 内无 rate limiter
// create 路径（F-03 全仓 grep 零命中），故 create 侧无第四处盲 append；
// 但 loader.Load 会加载 cfg.RLimiters（loader.go:218-221，第二个同名项
// 在 RateLimiterRegistry.Register 处报 registry: duplicate object、
// program.Start 返回错误、agent 退出），毒化 rlimiters 段与服务/链/
// 限流器毒化同型。F-04 已在 x/api 侧给 rate_limiter create 按名去重，
// 此处补自愈一侧，缺一面自愈即不完整。
func HealPersistedRLimiters(cfg *Config) ([]string, error) {
	removed := DeduplicateRLimiters(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateRLimiters removes later entries in cfg.RLimiters that repeat
// an earlier rate limiter name, keeping the first occurrence. Nil entries
// are kept as-is.
func DeduplicateRLimiters(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.RLimiters, func(lim *LimiterConfig) string { return lim.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.RLimiters = kept
	return removed
}

// R2-A01-001: 启动自愈去重补齐全部命名切片。R17/R18/INT 三代自愈只接线
// 了 service / chain / limiter / climiter / rlimiter 五类，但 loader.Load
// 对 Config 的全部 17 类命名切片一律按名 Register、遇重名即返回
// registry: duplicate object、program.Start 失败退出——其余 12 类
// （hop / auther / admission / bypass / resolver / hosts / ingress /
// router / sd / recorder / observer / logger）的毒化文件没有任何生路：
// agent 致命退出、文件不被清理、服务管理器重启循环、节点永久离线
// （hop 与 bypass 已实证，resolver 同型复证）。本节按 DeduplicateServices
// 的同一口径（保留首次出现、名按 TrimSpace 后比较、nil 项原样保留）为
// 12 类补齐 Deduplicate*/HealPersisted*，并以 HealPersistedDuplicates
// 作为全集聚合入口：namedHealKinds 是与 Config 命名切片全集对齐的闭合
// 枚举，r2_a01_001 测试以反射枚举 Config 字段断言差集为 ∅——将来
// Config 新增命名切片而未接线自愈时测试直接失败，不等下一轮审计。
func HealPersistedHops(cfg *Config) ([]string, error) {
	removed := DeduplicateHops(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateHops removes later entries in cfg.Hops that repeat an earlier
// hop name, keeping the first occurrence. Nil entries are kept as-is.
func DeduplicateHops(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Hops, func(h *HopConfig) string { return h.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Hops = kept
	return removed
}

func HealPersistedAuthers(cfg *Config) ([]string, error) {
	removed := DeduplicateAuthers(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateAuthers removes later entries in cfg.Authers that repeat an
// earlier auther name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateAuthers(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Authers, func(a *AutherConfig) string { return a.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Authers = kept
	return removed
}

func HealPersistedAdmissions(cfg *Config) ([]string, error) {
	removed := DeduplicateAdmissions(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateAdmissions removes later entries in cfg.Admissions that
// repeat an earlier admission name, keeping the first occurrence. Nil
// entries are kept as-is.
func DeduplicateAdmissions(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Admissions, func(a *AdmissionConfig) string { return a.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Admissions = kept
	return removed
}

func HealPersistedBypasses(cfg *Config) ([]string, error) {
	removed := DeduplicateBypasses(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateBypasses removes later entries in cfg.Bypasses that repeat an
// earlier bypass name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateBypasses(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Bypasses, func(b *BypassConfig) string { return b.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Bypasses = kept
	return removed
}

func HealPersistedResolvers(cfg *Config) ([]string, error) {
	removed := DeduplicateResolvers(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateResolvers removes later entries in cfg.Resolvers that repeat
// an earlier resolver name, keeping the first occurrence. Nil entries are
// kept as-is.
func DeduplicateResolvers(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Resolvers, func(r *ResolverConfig) string { return r.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Resolvers = kept
	return removed
}

func HealPersistedHosts(cfg *Config) ([]string, error) {
	removed := DeduplicateHosts(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateHosts removes later entries in cfg.Hosts that repeat an
// earlier hosts name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateHosts(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Hosts, func(h *HostsConfig) string { return h.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Hosts = kept
	return removed
}

func HealPersistedIngresses(cfg *Config) ([]string, error) {
	removed := DeduplicateIngresses(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateIngresses removes later entries in cfg.Ingresses that repeat
// an earlier ingress name, keeping the first occurrence. Nil entries are
// kept as-is.
func DeduplicateIngresses(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Ingresses, func(i *IngressConfig) string { return i.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Ingresses = kept
	return removed
}

func HealPersistedRouters(cfg *Config) ([]string, error) {
	removed := DeduplicateRouters(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateRouters removes later entries in cfg.Routers that repeat an
// earlier router name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateRouters(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Routers, func(r *RouterConfig) string { return r.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Routers = kept
	return removed
}

func HealPersistedSDs(cfg *Config) ([]string, error) {
	removed := DeduplicateSDs(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateSDs removes later entries in cfg.SDs that repeat an earlier
// sd name, keeping the first occurrence. Nil entries are kept as-is.
func DeduplicateSDs(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.SDs, func(s *SDConfig) string { return s.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.SDs = kept
	return removed
}

func HealPersistedRecorders(cfg *Config) ([]string, error) {
	removed := DeduplicateRecorders(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateRecorders removes later entries in cfg.Recorders that repeat
// an earlier recorder name, keeping the first occurrence. Nil entries are
// kept as-is.
func DeduplicateRecorders(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Recorders, func(r *RecorderConfig) string { return r.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Recorders = kept
	return removed
}

func HealPersistedObservers(cfg *Config) ([]string, error) {
	removed := DeduplicateObservers(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateObservers removes later entries in cfg.Observers that repeat
// an earlier observer name, keeping the first occurrence. Nil entries are
// kept as-is.
func DeduplicateObservers(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Observers, func(o *ObserverConfig) string { return o.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Observers = kept
	return removed
}

func HealPersistedLoggers(cfg *Config) ([]string, error) {
	removed := DeduplicateLoggers(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// DeduplicateLoggers removes later entries in cfg.Loggers that repeat an
// earlier logger name, keeping the first occurrence. Nil entries are kept
// as-is.
func DeduplicateLoggers(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	kept, removed := dedupeNamed(cfg.Loggers, func(l *LoggerConfig) string { return l.Name })
	if len(removed) == 0 {
		return nil
	}
	cfg.Loggers = kept
	return removed
}

// DuplicateHeal reports one named category healed by
// HealPersistedDuplicates: the category label, the removed duplicate
// names, and the re-persist error when the healed config could not be
// written back (the in-memory config is healed either way).
type DuplicateHeal struct {
	Kind    string
	Removed []string
	Err     error
}

// namedHealKinds is the closed enumeration of every named slice in
// Config, in struct field order. HealPersistedDuplicates walks exactly
// this table; the R2-A01-001 regression test enumerates Config's named
// slices by reflection and fails if this table and the struct ever drift
// apart (差集 ∅).
var namedHealKinds = []struct {
	kind string
	heal func(*Config) ([]string, error)
}{
	{"service", HealPersistedServices},
	{"chain", HealPersistedChains},
	{"hop", HealPersistedHops},
	{"auther", HealPersistedAuthers},
	{"admission", HealPersistedAdmissions},
	{"bypass", HealPersistedBypasses},
	{"resolver", HealPersistedResolvers},
	{"hosts", HealPersistedHosts},
	{"ingress", HealPersistedIngresses},
	{"router", HealPersistedRouters},
	{"sd", HealPersistedSDs},
	{"recorder", HealPersistedRecorders},
	{"limiter", HealPersistedLimiters},
	{"conn limiter", HealPersistedCLimiters},
	{"rate limiter", HealPersistedRLimiters},
	{"observer", HealPersistedObservers},
	{"logger", HealPersistedLoggers},
}

// HealPersistedDuplicates dedupes every named slice of cfg (all 17
// categories, see namedHealKinds) and re-persists after each category
// that changed. It returns one DuplicateHeal per category that had
// duplicates removed, in table order; a clean (or nil) config returns
// nil and triggers no persist write.
func HealPersistedDuplicates(cfg *Config) []DuplicateHeal {
	if cfg == nil {
		return nil
	}
	var heals []DuplicateHeal
	for _, entry := range namedHealKinds {
		removed, err := entry.heal(cfg)
		if len(removed) == 0 {
			continue
		}
		heals = append(heals, DuplicateHeal{Kind: entry.kind, Removed: removed, Err: err})
	}
	return heals
}

// R20-F04: 启动自愈剪无引用 conn limiter（存量孤儿清理）。
// F-03（R19）只防新增：删转发路径补发 DeleteCLimiters 后不再产生新孤儿，
// 但存量孤儿（测试机 gost.json 内 rule_conn_limit_12 ["$ 7"] 与
// rule_conn_limit_2 ["$ 1"]）永久残留——启动自愈此前只按名去重，面板亦无
// 清扫入口。本函数补自愈的剪除一侧。
//
// 引用集 = 全部服务 ServiceConfig.CLimiter 字段的逗号分隔名（与
// x/config/parsing/service resolveConnLimiter 的解析口径一致：逗号切分、
// TrimSpace、空段丢弃）。全仓 grep 证实服务是 conn limiter 的唯一消费方：
// 链/跳点/admission 均无 climiter 字段，CLI 建服务亦经同一 CLimiter 字段
// 挂接（x/config/cmd/cmd.go）；handler 的 Limiter 字段挂的是 traffic
// limiter，不在此列。
//
// 安全线：`user_conn_limit_*` 永不剪——同用户全部转发共享，面板可能在无
// 服务引用它的间隙仍视其为有效（见 go-backend buildConnLimiterConfigs）；
// 即使误删，面板下次同步也会重新 AddCLimiters（已存在则走 UpdateCLimiters），
// 故剪错亦可自愈，但按任务要求永不剪。只动 CLimiters 一类，traffic /
// rate limiter 一律不动；nil 项原样保留（与 Deduplicate* 同口径）。
// 调用方须在去重之后调用本函数，使引用集按去重后的存活服务算。
const userConnLimiterPrefix = "user_conn_limit_"

// HealPersistedOrphanCLimiters 剪掉 cfg 内全部无引用 conn limiter（见
// PruneUnreferencedCLimiters），剪掉后立即重新落盘；干净配置不触发写。
// 与 HealPersisted* 同口径：err 仅在剪掉后落盘失败时非 nil，内存配置
// 无论如何已被剪除，调用方应告警、不得阻塞启动（下次启动会再次自愈）。
func HealPersistedOrphanCLimiters(cfg *Config) ([]string, error) {
	removed := PruneUnreferencedCLimiters(cfg)
	if len(removed) == 0 {
		return nil, nil
	}
	if err := PersistNow(cfg); err != nil {
		return removed, err
	}
	return removed, nil
}

// PersistHealReport is the outcome of one HealPersistedConfig pass,
// step by step, so each caller can log with its own prefix while the
// heal sequence itself lives in exactly one place.
type PersistHealReport struct {
	// Stripped describes the nil items removed by step 1
	// (StripNilConfigItems), in its "N nil kind(s)" description
	// form. StripPersistErr is the re-persist error after that
	// step (the in-memory config is healed either way).
	Stripped        []string
	StripPersistErr error
	// Duplicates is step 2's per-category result
	// (HealPersistedDuplicates; each entry re-persists itself).
	Duplicates []DuplicateHeal
	// Pruned lists the unreferenced conn limiters removed by
	// step 3 (HealPersistedOrphanCLimiters); PrunePersistErr is
	// that step's re-persist error.
	Pruned          []string
	PrunePersistErr error
}

// Removed flattens the report into a single ordered list: nil-item
// descriptions, then duplicate names per category, then pruned
// conn limiter names — the same concatenation the startup caller
// historically returned. Nil when nothing was healed.
func (r *PersistHealReport) Removed() []string {
	if r == nil {
		return nil
	}
	var removed []string
	removed = append(removed, r.Stripped...)
	for _, heal := range r.Duplicates {
		removed = append(removed, heal.Removed...)
	}
	removed = append(removed, r.Pruned...)
	return removed
}

// HealPersistedConfig applies the full persisted-config self-heal
// sequence, in the one canonical order:
//
//  1. StripNilConfigItems — drop nil items read back from persisted
//     JSON nulls, then re-persist;
//  2. HealPersistedDuplicates — dedupe all 17 named slices
//     (re-persists per healed category);
//  3. HealPersistedOrphanCLimiters — prune conn limiters no live
//     service references (after dedupe, so the reference set is
//     computed on the surviving services), then re-persist.
//
// R3-A01-003: this is the single shared entry for every config-load
// path — program startup/SIGHUP and the local management API's
// reload handler both call here. The API reload used to run step 1
// only, so a duplicate-name-poisoned gost.json healed on restart
// but failed API reloads forever with "registry: duplicate object".
// Persist failures are reported in the report, never returned as a
// blocking error: the in-memory config is healed either way and
// the next load heals again.
func HealPersistedConfig(cfg *Config) *PersistHealReport {
	report := &PersistHealReport{}
	if cfg == nil {
		return report
	}
	if stripped := StripNilConfigItems(cfg); len(stripped) > 0 {
		report.Stripped = stripped
		report.StripPersistErr = PersistNow(cfg)
	}
	report.Duplicates = HealPersistedDuplicates(cfg)
	report.Pruned, report.PrunePersistErr = HealPersistedOrphanCLimiters(cfg)
	return report
}

// PruneUnreferencedCLimiters 就地剪掉 cfg.CLimiters 中无任何服务引用的项
// （名按 TrimSpace 后比较），返回被剪掉的名字（原名、按原顺序）；无剪除
// 时返回 nil 且不改动 cfg。nil cfg 返回 nil；nil 服务项跳过；nil
// climiter 项原样保留。
func PruneUnreferencedCLimiters(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	referenced := make(map[string]struct{}, len(cfg.CLimiters))
	for _, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		for _, name := range strings.Split(svc.CLimiter, ",") {
			if name = strings.TrimSpace(name); name != "" {
				referenced[name] = struct{}{}
			}
		}
	}
	var removed []string
	kept := cfg.CLimiters[:0]
	for _, lim := range cfg.CLimiters {
		if lim == nil {
			kept = append(kept, lim)
			continue
		}
		name := strings.TrimSpace(lim.Name)
		if _, ok := referenced[name]; ok {
			kept = append(kept, lim)
			continue
		}
		if strings.HasPrefix(name, userConnLimiterPrefix) {
			kept = append(kept, lim)
			continue
		}
		removed = append(removed, lim.Name)
	}
	if len(removed) == 0 {
		return nil
	}
	cfg.CLimiters = kept
	return removed
}

// R19-F02: 剥离全部 17 类命名切片中的 nil 项（落盘 JSON null 读入后的
// 内存形态），专用于启动/重载自愈。nil 项在此被清除并重新落盘——nil 项
// 拒绝落盘、不得进自愈保留；Deduplicate* 保持“nil 项原样保留”的已证稳
// 口径不动（见 r18_fix_f03_test.go 的断言）。运行时 update/delete 入口
// 亦只跳过 nil、不清除（见 x/api、x/socket 的 R19-F02 守卫）。
// 返回按类记的清除描述（如 "2 nil service(s)"），无清除时返回 nil。
// cfg 为 nil 时返回 nil，不改动任何配置。
func StripNilConfigItems(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	var stripped []string
	note := func(kind string, n int) {
		if n > 0 {
			stripped = append(stripped, fmt.Sprintf("%d nil %s(s)", n, kind))
		}
	}
	// D-NEW-16 (heal log naming): the heal log is the only trace of
	// a poisoned nested entry on a real cold start — the parser
	// guards never run because the heal strips first. A bare
	// "1 nil service recorder(s)" does not say which service on a
	// multi-service node, so the admin still has to grep the file.
	// Name the service in the two service-loop notes, one entry
	// per service so the count and the name always line up.
	// D-R4-NEW-01: the same bare-line problem applied to the other
	// nested strips — two resolvers each losing a nameserver
	// logged two identical "1 nil resolver nameserver(s)" lines.
	// Name the parent in every nested note below (noteIn), one
	// entry per parent. Hop nodes are stripped in two passes
	// (chain hops, then top-level hops) sharing the same kind
	// text, so the chain pass names both the chain and the hop
	// while the top-level pass names the hop (noteChainHopNode).
	// The 17 top-level strips keep the bare note(): a nil top-level
	// entry has no name to point at, so there is nothing to name.
	noteSvc := func(kind string, n int, svcName string) {
		if n > 0 {
			stripped = append(stripped, fmt.Sprintf("%d nil %s(s) in service %q", n, kind, svcName))
		}
	}
	noteIn := func(kind string, n int, parentKind, parentName string) {
		if n > 0 {
			stripped = append(stripped, fmt.Sprintf("%d nil %s(s) in %s %q", n, kind, parentKind, parentName))
		}
	}
	noteChainHopNode := func(n int, chainName, hopName string) {
		if n > 0 {
			stripped = append(stripped, fmt.Sprintf("%d nil hop node(s) in chain %q hop %q", n, chainName, hopName))
		}
	}
	if kept, n := stripNil(cfg.Services); n > 0 {
		cfg.Services = kept
		note("service", n)
	}
	if kept, n := stripNil(cfg.Chains); n > 0 {
		cfg.Chains = kept
		note("chain", n)
	}
	if kept, n := stripNil(cfg.Hops); n > 0 {
		cfg.Hops = kept
		note("hop", n)
	}
	if kept, n := stripNil(cfg.Authers); n > 0 {
		cfg.Authers = kept
		note("auther", n)
	}
	if kept, n := stripNil(cfg.Admissions); n > 0 {
		cfg.Admissions = kept
		note("admission", n)
	}
	if kept, n := stripNil(cfg.Bypasses); n > 0 {
		cfg.Bypasses = kept
		note("bypass", n)
	}
	if kept, n := stripNil(cfg.Resolvers); n > 0 {
		cfg.Resolvers = kept
		note("resolver", n)
	}
	if kept, n := stripNil(cfg.Hosts); n > 0 {
		cfg.Hosts = kept
		note("hosts", n)
	}
	if kept, n := stripNil(cfg.Ingresses); n > 0 {
		cfg.Ingresses = kept
		note("ingress", n)
	}
	if kept, n := stripNil(cfg.Routers); n > 0 {
		cfg.Routers = kept
		note("router", n)
	}
	if kept, n := stripNil(cfg.SDs); n > 0 {
		cfg.SDs = kept
		note("sd", n)
	}
	if kept, n := stripNil(cfg.Observers); n > 0 {
		cfg.Observers = kept
		note("observer", n)
	}
	if kept, n := stripNil(cfg.Recorders); n > 0 {
		cfg.Recorders = kept
		note("recorder", n)
	}
	if kept, n := stripNil(cfg.Limiters); n > 0 {
		cfg.Limiters = kept
		note("limiter", n)
	}
	if kept, n := stripNil(cfg.CLimiters); n > 0 {
		cfg.CLimiters = kept
		note("conn limiter", n)
	}
	if kept, n := stripNil(cfg.RLimiters); n > 0 {
		cfg.RLimiters = kept
		note("rate limiter", n)
	}
	if kept, n := stripNil(cfg.Loggers); n > 0 {
		cfg.Loggers = kept
		note("logger", n)
	}
	// D-LANE-NEW-01: nested nulls survive the top-level strip above
	// and reach the parsers alive — a null inside authers[].auths[],
	// hosts[].mappings[] or ingresses[].rules[] dereferenced the
	// entry and panicked cold-start LoadLenient. Strip the nested
	// nils too, so the persisted file is healed the same way the
	// top level already was. The parsers keep their own nil guards
	// as defence in depth (a config built in memory, bypassing
	// this heal, must still not panic).
	for _, au := range cfg.Authers {
		if au == nil {
			continue
		}
		if kept, n := stripNil(au.Auths); n > 0 {
			au.Auths = kept
			noteIn("auther auth", n, "auther", au.Name)
		}
	}
	// D-NEW-16: resolvers[].nameservers[] was the last nested nil
	// entry with no strip — a null nameserver survived the heal,
	// was written back to the persisted file, and re-warned on
	// every startup. Strip it like the other nested nils; the
	// resolver parser keeps its own nil guard as defence in depth.
	for _, rc := range cfg.Resolvers {
		if rc == nil {
			continue
		}
		if kept, n := stripNil(rc.Nameservers); n > 0 {
			rc.Nameservers = kept
			noteIn("resolver nameserver", n, "resolver", rc.Name)
		}
	}
	for _, hm := range cfg.Hosts {
		if hm == nil {
			continue
		}
		if kept, n := stripNil(hm.Mappings); n > 0 {
			hm.Mappings = kept
			noteIn("hosts mapping", n, "hosts", hm.Name)
		}
	}
	for _, ig := range cfg.Ingresses {
		if ig == nil {
			continue
		}
		if kept, n := stripNil(ig.Rules); n > 0 {
			ig.Rules = kept
			noteIn("ingress rule", n, "ingress", ig.Name)
		}
	}
	for _, ch := range cfg.Chains {
		if ch == nil {
			continue
		}
		if kept, n := stripNil(ch.Hops); n > 0 {
			ch.Hops = kept
			noteIn("chain hop", n, "chain", ch.Name)
		}
		for _, hop := range ch.Hops {
			if hop == nil {
				continue
			}
			if kept, n := stripNil(hop.Nodes); n > 0 {
				hop.Nodes = kept
				noteChainHopNode(n, ch.Name, hop.Name)
			}
		}
	}
	for _, hop := range cfg.Hops {
		if hop == nil {
			continue
		}
		if kept, n := stripNil(hop.Nodes); n > 0 {
			hop.Nodes = kept
			noteIn("hop node", n, "hop", hop.Name)
		}
	}
	for _, rt := range cfg.Routers {
		if rt == nil {
			continue
		}
		if kept, n := stripNil(rt.Routes); n > 0 {
			rt.Routes = kept
			noteIn("router route", n, "router", rt.Name)
		}
	}
	for _, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		if svc.Forwarder != nil {
			if kept, n := stripNil(svc.Forwarder.Nodes); n > 0 {
				svc.Forwarder.Nodes = kept
				noteSvc("forwarder node", n, svc.Name)
			}
		}
		// D-NEW-13: a null inside services[].recorders[] is the
		// one nested nil D-LANE-NEW-01 missed — it reached
		// ParseService alive and panicked cold-start
		// LoadLenient. Strip it here so the persisted file is
		// healed like the other nested nils; the parser keeps
		// its own nil guard as defence in depth.
		if kept, n := stripNil(svc.Recorders); n > 0 {
			svc.Recorders = kept
			noteSvc("service recorder", n, svc.Name)
		}
	}
	return stripped
}

// stripNil removes nil entries from items, returning the kept slice and the
// removed count. The kept slice reuses the backing array (same idiom as
// DeduplicateServices); callers reassign the result only when count > 0.
func stripNil[T any](items []*T) ([]*T, int) {
	kept := items[:0]
	removed := 0
	for _, item := range items {
		if item == nil {
			removed++
			continue
		}
		kept = append(kept, item)
	}
	return kept, removed
}

// dedupeNamed is the shared first-wins dedupe behind DeduplicateChains /
// DeduplicateLimiters / DeduplicateCLimiters / DeduplicateRLimiters: names compared after trimming
// whitespace, nil entries kept as-is. It returns the kept slice and the
// removed names (untrimmed, in removal order); when nothing was removed it
// returns (nil, nil) so callers leave the config untouched.
func dedupeNamed[T any](items []*T, nameOf func(*T) string) ([]*T, []string) {
	seen := make(map[string]struct{}, len(items))
	var removed []string
	kept := items[:0]
	for _, item := range items {
		if item == nil {
			kept = append(kept, item)
			continue
		}
		name := strings.TrimSpace(nameOf(item))
		if _, ok := seen[name]; ok {
			removed = append(removed, nameOf(item))
			continue
		}
		seen[name] = struct{}{}
		kept = append(kept, item)
	}
	if len(removed) == 0 {
		return nil, nil
	}
	return kept, removed
}
