package nftables

import (
	"context"
	"errors"
)

type Manager struct {
	runner Runner
	// instance is this panel install's instance key (OVO_INSTANCE;
	// "" is the default instance). It joins installID in the table
	// derivation for the plan-less operations (CollectCounters,
	// Clear); Reconcile takes the table from the plan, which the
	// handler fills with the same two keys, so the two always agree.
	instance string
	// installID is this panel install's per-install identity
	// (OVO_INSTALL_ID; R18-C3-02). It joins instance in the table
	// derivation; "" keeps the legacy instance-only derivation.
	installID string
}

func NewManager(runner Runner) *Manager {
	return NewManagerWithInstance(runner, "")
}

// NewManagerWithInstance builds a Manager for a non-default panel
// instance; the handler passes panelInstanceID() here.
func NewManagerWithInstance(runner Runner, instance string) *Manager {
	return NewManagerWithInstall(runner, instance, "")
}

// NewManagerWithInstall builds a Manager for a panel instance with
// its per-install identity; the handler passes panelInstanceID()
// and panelInstallID() here. Empty installID keeps the legacy
// instance-only table derivation (smooth migration for deployed
// installs without an identity on file).
func NewManagerWithInstall(runner Runner, instance, installID string) *Manager {
	if runner == nil {
		runner = NewSSHRunnerWithInstall(instance, installID)
	}
	return &Manager{runner: runner, instance: instance, installID: installID}
}

// tableName returns this panel install's nft table.
func (m *Manager) tableName() string {
	if m == nil {
		return TableNameForInstance("")
	}
	return TableNameForInstall(m.instance, m.installID)
}

func (m *Manager) Test(ctx context.Context, cfg SSHConfig) error {
	if err := m.ensureInitialized(); err != nil {
		return err
	}
	return m.runner.Test(ctx, cfg)
}

// ProbeHostKeyFingerprint 取回对端呈现的 SSH 主机密钥指纹（TOFU 钉入
// 用，见包级同名函数：不发送任何凭据）。探针不执行远程命令，故不经
// runner，直接走包级实现。
func (m *Manager) ProbeHostKeyFingerprint(ctx context.Context, cfg SSHConfig) (string, error) {
	if err := m.ensureInitialized(); err != nil {
		return "", err
	}
	return ProbeHostKeyFingerprint(ctx, cfg)
}

func (m *Manager) Reconcile(ctx context.Context, cfg SSHConfig, plan NodePlan) (ApplyResult, error) {
	if err := m.ensureInitialized(); err != nil {
		return ApplyResult{}, err
	}
	// C3-01：渲染层单点校验——非法 TargetHost 整单拒绝，脚本不下发。
	if err := ValidatePlan(plan); err != nil {
		return ApplyResult{}, err
	}
	result := ApplyResult{
		NodeID: plan.NodeID,
		Script: RenderTable(plan),
		Hashes: PlanHashes(plan),
	}
	if err := m.runner.ApplyScript(ctx, cfg, plan.TableName(), result.Script, plan.MigratePlainTables); err != nil {
		return ApplyResult{}, err
	}
	return result, nil
}

func (m *Manager) Clear(ctx context.Context, cfg SSHConfig, migratePlain bool) error {
	if err := m.ensureInitialized(); err != nil {
		return err
	}
	// C-C7-01：Clear 渲染必须与 tableName() 同口径（instance +
	// installID）——此前只填 InstanceID，脚本内表名是旧口径
	// ovo_<sha256(instance)>，而传给 runner 的表名是安装隔离口径
	// ovo_<sha256(instance|installID)>；buildApplyCommand 先删表
	// 参数的表、再原样加载脚本，两表错位时旧表残留、新表为空。
	// 与 Reconcile（plan.TableName()）同口径。
	script := RenderTable(NodePlan{InstanceID: m.instance, InstallID: m.installID})
	// B-01: Clear shares buildApplyCommand's migration gate with
	// Reconcile, so it takes the same ownership proof from the
	// caller (the handler, from nft_rule_binding rows). Without
	// proof Clear deletes only this install's isolated table; a
	// plain table left behind is residue, but deleting it unproven
	// is exactly the bug this gate closes.
	if err := m.runner.ApplyScript(ctx, cfg, m.tableName(), script, migratePlain); err != nil {
		return err
	}
	// 节点清理同时删除暂停过滤表：封禁端口随表释放，否则端口被新
	// 转发复用后仍会被残留封禁静默 drop。
	if runner, ok := m.runner.(interface {
		ClearBlocks(context.Context, SSHConfig) error
	}); ok {
		return runner.ClearBlocks(ctx, cfg)
	}
	return nil
}

func (m *Manager) CollectCounters(ctx context.Context, cfg SSHConfig) ([]CounterSample, error) {
	if err := m.ensureInitialized(); err != nil {
		return nil, err
	}
	table := m.tableName()
	raw, err := m.runner.ListTableJSON(ctx, cfg, table)
	if err != nil {
		return nil, err
	}
	return ParseCounterSamples(raw, table)
}

func (m *Manager) ensureInitialized() error {
	if m == nil || m.runner == nil {
		return errors.New("nftables manager not initialized")
	}
	return nil
}
