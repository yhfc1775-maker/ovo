package middleware

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// R2-F4-01 回归门：管理员面禁止把仓储层错误原文直出给调用方。
//
// 机制谓词（F4 §B.1）：管理员可达端点以 response.Err /
// response.ErrDefault 把错误原文写入客户端回执。首轮 F4-01 只登记
// 3 点、W2 称同族由 3 扩至 26 处全收口，但其作用域只覆盖 5 文件
// 函数集，user_inbound.go／user_subscription.go 两文件与套餐隧道
// 面 23 处残留（掉表法行为证实 3 端点回 `SQL logic error: no such
// table…`）；本人面（getMyInbounds／userSubscriptionMine）已走
// respondInternalError 泛化，与管理员面同族分叉。本门把管理员面
// 的同口径钉死：仓储源错误原文一律不得进回执，须记日志＋通用文
// 案（respondInternalError）。
//
// 判定是污染分析，不是字面量 grep（W8 窄谓词只认字面量 `err`，漏
// 计異名变量 41＋Sprintf 嵌套 7——R2-F4-02）：回执消息实参含仓储
// 错误文本当且仅当——
//   - 实参子树含 `.Error()` 调用且其接收者是仓储污染的错误值；
//   - 实参是 fmt.Sprintf／Sprint／`+` 拼接且任一操作数含仓储错
//     误文本（错误值以 %v 插值同样计入）；
//   - 实参是先落入变量的消息（如 `msg := err.Error()`、
//     `rollbackErrs = append(rollbackErrs, rbErr.Error())`），沿
//     主导赋值链追溯仍含仓储错误文本。
// 错误值的仓储污染（与 unauth 门的 errExprTainted 同族、扩两
// 处）：主导赋值是 h.repo.* 调用；错误构造器（fmt.Errorf／
// errors.New／Join）任一实参污染；同包被调函数任一 return 的末
// 位错误污染（一层展开、深度上限 6，参数按调用点实参绑定——
// 如 markRepoError(err) 的透明包装、errString(err) 的文本透传
// 均靠绑定判定）；gorm 句柄的 `.Error` 字段（`tx.Commit().Error`，
// 句柄源自 h.repo.BeginTx()）。无法追溯来源的标识符（形参／字
// 段直入）不判污染（已知局限，见 adminErrTainted 注释）；主导
// 赋值按源码位置取最近一次，不建模控制流，分支内重赋值可能漏
// 报——该形态须人工复核。
//
// 推导（全部机械）：
//   1. 管理员面路由集取自 routeClassification 中 classAdmin 的
//      全部条目（与分类普查门同一真值源）；
//   2. 每条管理员路由的入口函数从 handler.go 的 Register 调用点
//      AST 提取（`h.<fn>` 直挂；备份清单循环注册按复合字面量展
//      开、双前缀齐全）；
//   3. 入口函数体（及一层同包被调函数体，防经手 helper 中转直
//      出）内，凡 response.Err／ErrDefault 的消息实参含仓储错误
//      文本即违规；F1-B1-NEW-01 起同扫 appendBatchFailureReason
//      的 reason 实参（下标 3）——批量 Reason 通道同样是回面，
//      且不经 batchFailureErr 净化。F2-X-NEW-01 起同扫
//      appendBatchFailure 的 err 实参（下标 3）：batchFailureErr
//      只泛化已标记错误（repoError／StorageError），未标记的
//      gorm 原错原样进 Reason——“走 batchFailureErr 即净化”的
//      前提不成立（8 处漏网的根因）。故该通道违规当且仅当
//      「仓储来源且未标记」（adminErrTainted 且非 adminErrMarked）：
//      源头已标记（getTunnelRecord 等内含 markRepoError）或业务／
//      agent 错不违规；batchFailureErr(...) 包装本身计为已净化。
//      已知局限：谓词看不见“标记”，只能认调用点的包装形态——
//      batchFailureErr(未标记错) 在谓词下仍算净化（与 46 处既有
//      站点的记账一致：其安全依赖调用点按已定 idiom 先标记，
//      详见 fix-X.md）；闭包中转（failureErr 之类）按调用点实参
//      判定（adminClosureCallArgs）。
// 固定校验文案天然沉默：`Err(403, "无权限")`、`ErrDefault("请求
// 参数错误")` 等字面量消息无污染；校验错（parseTrafficLimit 的
// flowErr、normalizeAndValidateConfigValue、HashPassword 安全
// 错）与数据面清理错的来源不是仓储层，同样沉默——F4 §B.1 的
// 8 处非仓储对照点是本门的真阴性锚。
//
// 推导完整性以锚点断言兜底：三面 9 个管理员入口必须都在推导结果
// 内（user-inbound／user-subscription／tunnel/user 三面），推导
// 集过小即红，门不得以空集假绿；合成变异自检另证谓词本身成立
// （直出／Sprintf／異名变量／被调转手／tx 字段五形态必抓、合规
// 与校验错形态必沉默）。

// adminRouteEntryFns 从 handler.go 的 Register 调用点推导管理员
// 路由 → 入口函数名。分类表（routeClassification）是管理员集的
// 唯一真值源；注册形态与分类对不上（管理员路由无注册点）即
// fatal。备份清单循环注册（`for _, route := range []struct{...}`
// ＋双前缀）按复合字面量展开。
func adminRouteEntryFns(t *testing.T, backendRoot string) map[string]string {
	t.Helper()
	admin := map[string]bool{}
	for _, e := range routeClassification {
		if e.class == classAdmin {
			admin[e.path] = true
		}
	}

	_, handlerAST, _, err := parseGoFileAST(filepath.Join(backendRoot, filepath.FromSlash(handlerRelFile)))
	if err != nil {
		t.Fatalf("gate: parse handler.go: %v", err)
	}

	entries := map[string]string{}
	addEntry := func(pattern, fn string) {
		if admin[pattern] {
			entries[pattern] = fn
		}
	}
	// 备份清单循环展开：`for _, route := range []struct{path, fn}
	// {{path, fn}, ...}`，双前缀（原路径与 /api/v1+原路径）齐全。
	ast.Inspect(handlerAST, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		cl, ok := rs.X.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, elt := range cl.Elts {
			pair, ok := elt.(*ast.CompositeLit)
			if !ok || len(pair.Elts) != 2 {
				continue
			}
			pathLit, ok := pair.Elts[0].(*ast.BasicLit)
			if !ok || pathLit.Kind != token.STRING {
				continue
			}
			path, uerr := strconv.Unquote(pathLit.Value)
			if uerr != nil {
				continue
			}
			fnSel, ok := pair.Elts[1].(*ast.SelectorExpr)
			if !ok {
				continue
			}
			if id, ok := fnSel.X.(*ast.Ident); !ok || id.Name != "h" {
				continue
			}
			addEntry(path, fnSel.Sel.Name)
			addEntry("/api/v1"+path, fnSel.Sel.Name)
		}
		return true
	})
	ast.Inspect(handlerAST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "mux" {
			return true
		}
		if len(call.Args) < 2 {
			return true
		}
		pathLit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || pathLit.Kind != token.STRING {
			return true
		}
		pattern, uerr := strconv.Unquote(pathLit.Value)
		if uerr != nil {
			return true
		}
		if !admin[pattern] {
			return true
		}
		switch a1 := call.Args[1].(type) {
		case *ast.SelectorExpr:
			// mux.HandleFunc(path, h.<fn>)
			if id, ok := a1.X.(*ast.Ident); ok && id.Name == "h" {
				entries[pattern] = a1.Sel.Name
			}
		}
		return true
	})

	// 锚点：R2-F4-01 三面 9 个管理员入口必须都在推导集内，且每
	// 条管理员路由都要有入口（/system-info 在 router.go 注册、
	// 处理体在 ws 包，非管理员面，不在本门面）。
	anchors := map[string]string{
		"/api/v1/user-inbound/list":        "getUserInbounds",
		"/api/v1/user-inbound/set":         "setUserInbounds",
		"/api/v1/user-subscription/list":   "userSubscriptionList",
		"/api/v1/user-subscription/set":    "userSubscriptionSet",
		"/api/v1/tunnel/user/list":         "userTunnelList",
		"/api/v1/tunnel/user/assign":       "userTunnelAssign",
		"/api/v1/tunnel/user/batch-assign": "userTunnelBatchAssign",
		"/api/v1/tunnel/user/remove":       "userTunnelRemove",
		"/api/v1/tunnel/user/update":       "userTunnelUpdate",
	}
	for pattern, wantFn := range anchors {
		if got, ok := entries[pattern]; !ok || got != wantFn {
			t.Fatalf("gate: admin route %q entry derivation = (%q, %v), want %q — extraction caliber broken", pattern, got, ok, wantFn)
		}
	}
	for p := range admin {
		if _, ok := entries[p]; !ok {
			t.Fatalf("gate: admin route %q has no derived entry function in handler.go Register", p)
		}
	}
	return entries
}

// ── 污染分析 ──────────────────────────────────────────────

// adminTaintEnv 是污染判定的上下文：当前函数体（主导赋值查
// 找）、声明集（被调展开）、展开深度与防环集、参数绑定（被调展
// 开时形参 → 调用点实参及其所在函数体——绑定表达式的来源查
// 找必须在调用方体内进行，形参本身在被调体内无赋值）。
type adminTaintEnv struct {
	decls   map[string]*handlerDecl
	body    *ast.BlockStmt
	depth   int
	visited map[string]bool
	pseen   map[token.Pos]bool
	bind    map[string]adminBoundExpr
}

// adminBoundExpr 是一次参数绑定：调用点实参表达式＋其实参所在
// 的函数体（主导赋值查找的域）。
type adminBoundExpr struct {
	expr ast.Expr
	body *ast.BlockStmt
}

func (e adminTaintEnv) child(body *ast.BlockStmt, bind map[string]adminBoundExpr) adminTaintEnv {
	return adminTaintEnv{
		decls:   e.decls,
		body:    body,
		depth:   e.depth + 1,
		visited: e.visited,
		pseen:   e.pseen,
		bind:    bind,
	}
}

// adminRepoRootedCall 报告调用是否仓储层方法：只认 h.repo.* 链
// （handler 约定 DB 访问一律经 h.repo 方法）。注意与 unauth 门
// 的 repoRootedCall 的区别：后者另认 repo／store／db 包名前缀，
// 会把 repo 包的纯函数（如 repo.NormalizeKCPNodeMemMB 的校验
// 错）误判为仓储错——本门只认方法链，包级纯函数不计入。
func adminRepoRootedCall(call *ast.CallExpr) bool {
	chain := selectorChain(call.Fun)
	if len(chain) < 2 {
		return false
	}
	return chain[0] == "h" && chain[1] == "repo"
}

// adminCalleeKey 取调用的同包被调键（h.<fn> 方法记
// "Handler.<fn>"，<fn>() 包级调用记原名），跨包／方法值调用返
// 回空。
func adminCalleeKey(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if id, ok := fun.X.(*ast.Ident); ok && id.Name == "h" {
			return "Handler." + fun.Sel.Name
		}
	}
	return ""
}

// adminBindParams 把被调声明的形参与调用点实参按位绑定（接收者
// 除外）；实参数少于形参时只绑已有部分。绑定带调用方体，供绑
// 定表达式的来源查找。
func adminBindParams(cd *handlerDecl, call *ast.CallExpr, callerBody *ast.BlockStmt) map[string]adminBoundExpr {
	bind := map[string]adminBoundExpr{}
	if cd.decl.Type == nil || cd.decl.Type.Params == nil {
		return bind
	}
	i := 0
	for _, field := range cd.decl.Type.Params.List {
		for _, name := range field.Names {
			if i < len(call.Args) {
				bind[name.Name] = adminBoundExpr{expr: call.Args[i], body: callerBody}
			}
			i++
		}
	}
	return bind
}

// adminExpandCallee 对同包被调函数逐条 return 的末位结果跑判定
// fn（错误值取末位、文本值取末位——Go 惯例 error 居末、单值返
// 回即本身）；深度上限 6，防环用 visited。
func adminExpandCallee(call *ast.CallExpr, env adminTaintEnv, fn func(ast.Expr, adminTaintEnv) bool, resultIndex ...int) bool {
	if env.depth >= 6 {
		return false
	}
	key := adminCalleeKey(call)
	if key == "" || env.visited[key] {
		return false
	}
	cd, ok := env.decls[key]
	if !ok || cd.decl.Body == nil {
		return false
	}
	env.visited[key] = true
	defer delete(env.visited, key)
	child := env.child(cd.decl.Body, adminBindParams(cd, call, env.body))
	tainted := false
	ast.Inspect(cd.decl.Body, func(m ast.Node) bool {
		if tainted || m == nil {
			return !tainted
		}
		if ret, ok := m.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
			index := len(ret.Results) - 1
			if len(resultIndex) > 0 {
				index = resultIndex[0]
			}
			if index < len(ret.Results) && fn(ret.Results[index], child) {
				tainted = true
				return false
			}
		}
		return true
	})
	return tainted
}

// adminTracesToRepo 报告表达式的值是否源自仓储层句柄：h.repo.*
// 调用本身，或其根标识符的主导赋值是仓储根调用（tx ←
// h.repo.BeginTx() 之类）。供 gorm 句柄 `.Error` 字段判定。
func adminTracesToRepo(e ast.Expr, env adminTaintEnv) bool {
	switch node := e.(type) {
	case *ast.CallExpr:
		if adminRepoRootedCall(node) {
			return true
		}
		return adminTracesToRepo(node.Fun, env)
	case *ast.SelectorExpr:
		return adminTracesToRepo(node.X, env)
	case *ast.Ident:
		prod := adminGoverningProducer(env.body, node.Name, node.Pos())
		if prod == nil || env.pseen[prod.Pos()] {
			return false
		}
		env.pseen[prod.Pos()] = true
		return adminTracesToRepo(prod, env)
	case *ast.ParenExpr:
		return adminTracesToRepo(node.X, env)
	}
	return false
}

// Follow only the blocks containing the sink. A guard in an unrelated sibling
// branch is not dominating and must not sanitize the value.
func adminGuardedRepositoryError(body *ast.BlockStmt, name string, before token.Pos) bool {
	if body == nil {
		return false
	}
	prod := governingProducer(body, name, before)
	for _, stmt := range body.List {
		if stmt.Pos() >= before {
			break
		}
		if branch, ok := stmt.(*ast.IfStmt); ok && branch.End() < before {
			guard := false
			ast.Inspect(branch.Cond, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || (id.Name != "respondInternalIfRepoError" && id.Name != "isRepoError") {
					return true
				}
				for _, arg := range call.Args {
					if id, ok := arg.(*ast.Ident); ok && id.Name == name {
						guard = true
					}
				}
				return true
			})
			if guard && len(branch.Body.List) > 0 {
				if _, ok := branch.Body.List[len(branch.Body.List)-1].(*ast.ReturnStmt); ok && (prod == nil || prod.Pos() < branch.Pos()) {
					return true
				}
			}
		}
		if stmt.Pos() < before && before < stmt.End() {
			found := false
			ast.Inspect(stmt, func(n ast.Node) bool {
				if block, ok := n.(*ast.BlockStmt); ok && block != body && block.Pos() < before && before < block.End() {
					if adminGuardedRepositoryError(block, name, before) {
						found = true
					}
					return false
				}
				return true
			})
			if found {
				return true
			}
		}
	}
	return false
}

// A call assigned to multiple names must trace the selected return value;
// treating a business message as the final error creates false positives.
func adminProducerResultIndex(body *ast.BlockStmt, name string, prod ast.Expr) int {
	result := -1
	ast.Inspect(body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Rhs) != 1 || len(a.Lhs) < 2 || a.Rhs[0].Pos() != prod.Pos() {
			return true
		}
		for i, lhs := range a.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name == name && i < len(a.Lhs)-1 {
				result = i
			}
		}
		return false
	})
	return result
}

// adminErrTainted 判定错误值表达式是否可能来自仓储层。流动只有
// 五条道：仓储根调用本身；错误构造器的实参；同包被调 return 的
// 末位错误（一层展开、参数按调用点实参绑定）；gorm 句柄 `.Error`
// 字段；标识符按主导赋值递归。无法追溯的标识符（入口函数形参／
// 字段直入）不判（已知局限：入口形参不携带错误值、字段直入的仓
// 储错须人工复核；本门的三面 9 入口内无字段直入形态）。
func adminErrTainted(e ast.Expr, env adminTaintEnv) bool {
	for {
		paren, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = paren.X
	}
	switch node := e.(type) {
	case *ast.StarExpr:
		return adminErrTainted(node.X, env)
	case *ast.Ident:
		if bound, ok := env.bind[node.Name]; ok {
			child := env
			child.body = bound.body
			child.bind = map[string]adminBoundExpr{}
			for k, v := range env.bind {
				if k != node.Name {
					child.bind[k] = v
				}
			}
			return adminErrTainted(bound.expr, child)
		}
		if node.Name == "nil" {
			return false
		}
		if adminGuardedRepositoryError(env.body, node.Name, node.Pos()) {
			return false
		}

		prod := adminGoverningProducer(env.body, node.Name, node.Pos())
		if prod == nil {
			// 闭包形参（F2-X-NEW-01）：failureErr 之类把
			// appendBatchFailure 藏进闭包的形态，形参在体外无
			// 赋值、主导赋值查不到；按同一体内的调用点实参判定，
			// 任一实参污染即污染。
			if litPos, cargs, ok := adminClosureCallArgs(env.body, node.Name, node.Pos()); ok && !env.pseen[litPos] {
				env.pseen[litPos] = true
				for _, a := range cargs {
					if adminErrTainted(a, env) {
						return true
					}
				}
			}
			return false
		}
		if env.pseen[prod.Pos()] {
			return false
		}
		if index := adminProducerResultIndex(env.body, node.Name, prod); index >= 0 {
			if call, ok := prod.(*ast.CallExpr); ok {
				return adminExpandCallee(call, env, adminTextTainted, index)
			}
		}
		env.pseen[prod.Pos()] = true
		return adminErrTainted(prod, env)
	case *ast.SelectorExpr:
		// gorm 句柄的 `.Error` 字段（如 tx.Commit().Error）：
		// 句柄源自仓储层即污染。
		if node.Sel.Name == "Error" {
			return adminTracesToRepo(node.X, env)
		}
		return false
	case *ast.CallExpr:
		if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "batchFailureErr" {
			return false
		}
		if adminRepoRootedCall(node) {
			return true
		}
		if isErrorConstructor(node) {
			for _, arg := range node.Args {
				if adminErrTainted(arg, env) || adminTextTainted(arg, env) {
					return true
				}
			}
			return false
		}
		return adminExpandCallee(node, env, adminErrTainted)
	case *ast.CompositeLit:
		for _, elt := range node.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if adminErrTainted(kv.Value, env) || adminTextTainted(kv.Value, env) {
					return true
				}
				continue
			}
			if adminErrTainted(elt, env) || adminTextTainted(elt, env) {
				return true
			}
		}
		return false
	}
	return false
}

// adminFreshEnv 复制污染判定环境、只换新的 visited／pseen 集：
// adminErrTainted 与 adminErrMarked 是同一表达式上的两道判定，
// 共用集会让先跑的一道把生产者位置记为“已见”，后跑的一道误判
// 为环而返回 false（对标记判定即误判为未标记、误报）。边界处
// 两道各用新鲜集；body／decls／bind／depth 保持一致。
func adminFreshEnv(env adminTaintEnv) adminTaintEnv {
	return adminTaintEnv{decls: env.decls, body: env.body, depth: env.depth, visited: map[string]bool{}, pseen: map[token.Pos]bool{}, bind: env.bind}
}

// adminClosureCallArgs 找到函数体内包含 usePos 的最内层函数字面
// 量所赋给的变量，返回该变量在同一体内的全部调用点上、对应形参
// 位置的实参。供闭包中转判定：failureErr 之类把 appendBatchFailure
// 藏进闭包的形态，形参本身在体外无赋值，主导赋值查不到，必须按
// 调用点实参判定。找不到字面量／变量／调用点时 ok=false。
// 返回字面量位置供调用方记 pseen 防环。
func adminClosureCallArgs(body *ast.BlockStmt, name string, usePos token.Pos) (token.Pos, []ast.Expr, bool) {
	if body == nil {
		return token.NoPos, nil, false
	}
	var lit *ast.FuncLit
	ast.Inspect(body, func(n ast.Node) bool {
		fl, ok := n.(*ast.FuncLit)
		if !ok || !(fl.Pos() < usePos && usePos < fl.End()) {
			return true
		}
		if lit == nil || fl.Pos() > lit.Pos() {
			lit = fl
		}
		return true
	})
	if lit == nil || lit.Type == nil || lit.Type.Params == nil {
		return token.NoPos, nil, false
	}
	idx := -1
	pos := 0
	for _, field := range lit.Type.Params.List {
		for _, pname := range field.Names {
			if pname.Name == name {
				idx = pos
			}
			pos++
		}
	}
	if idx < 0 {
		return token.NoPos, nil, false
	}
	varName := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if varName != "" {
			return false
		}
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range stmt.Rhs {
				if fl, ok := rhs.(*ast.FuncLit); ok && fl.Pos() == lit.Pos() {
					if i < len(stmt.Lhs) {
						if id, ok := stmt.Lhs[i].(*ast.Ident); ok {
							varName = id.Name
							return false
						}
					}
				}
			}
		case *ast.DeclStmt:
			if gd, ok := stmt.Decl.(*ast.GenDecl); ok {
				for _, spec := range gd.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for i, v := range vs.Values {
							if fl, ok := v.(*ast.FuncLit); ok && fl.Pos() == lit.Pos() {
								if i < len(vs.Names) {
									varName = vs.Names[i].Name
									return false
								}
							}
						}
					}
				}
			}
		}
		return true
	})
	if varName == "" {
		return token.NoPos, nil, false
	}
	var args []ast.Expr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != varName {
			return true
		}
		if idx < len(call.Args) {
			args = append(args, call.Args[idx])
		}
		return true
	})
	if len(args) == 0 {
		return token.NoPos, nil, false
	}
	return lit.Pos(), args, true
}

// adminErrMarked 报告错误值是否携带仓储标记（repoError／
// StorageError）：仅用于 appendBatchFailure 通道——batchFailureErr
// 只泛化已标记错误，未标记的仓储错原样进 Reason，故该通道违规当
// 且仅当「仓储来源且未标记」。response.Err／Reason 通道不用本判
// 定（直出即违规，标记与否不改变回执含原文的事实；合成自检
// pubMarkRepo 仍须被逮住）。
// 判定：markRepoError／batchFailureErr 包装本身计已标记；仓储根
// 调用原错计未标记；gorm 句柄 .Error 字段计未标记；错误构造器要
// 求全部污染实参均已标记（%w 保留 errors.As 链、%v 不保留——本
// 判定不区分动词，%v 携带已标记错误时判为已标记是已知局限；54
// 处重扫确认现行批量通道的 %w 包装均用 %w、无 %v 携带仓储错）；
// 同包被调函数要求其全部 return 的错误位均已标记或无仓储来源；
// 复合字面量（forwardDeleteDisclosureError 等）要求全部污染字段
// 均已标记。无法追溯来源的标识符计未标记（保守：adminErrTainted
// 已判污染时才查本判定，未知来源不判污染、走不到这里）。
func adminErrMarked(e ast.Expr, env adminTaintEnv) bool {
	for {
		paren, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = paren.X
	}
	switch node := e.(type) {
	case *ast.StarExpr:
		return adminErrMarked(node.X, env)
	case *ast.Ident:
		if node.Name == "nil" {
			return true
		}
		if bound, ok := env.bind[node.Name]; ok {
			child := env
			child.body = bound.body
			child.bind = map[string]adminBoundExpr{}
			for k, v := range env.bind {
				if k != node.Name {
					child.bind[k] = v
				}
			}
			return adminErrMarked(bound.expr, child)
		}
		prod := adminGoverningProducer(env.body, node.Name, node.Pos())
		if prod == nil {
			// 闭包形参：全部调用点实参均须已标记（或无仓储来
			// 源），任一未标记的仓储来源即未标记。
			if litPos, cargs, ok := adminClosureCallArgs(env.body, node.Name, node.Pos()); ok && !env.pseen[litPos] {
				env.pseen[litPos] = true
				for _, a := range cargs {
					if adminErrTainted(a, adminFreshEnv(env)) && !adminErrMarked(a, adminFreshEnv(env)) {
						return false
					}
				}
				return true
			}
			return false
		}
		if index := adminProducerResultIndex(env.body, node.Name, prod); index >= 0 {
			if call, ok := prod.(*ast.CallExpr); ok {
				return adminCalleeReturnsMarked(call, env, index)
			}
		}
		if env.pseen[prod.Pos()] {
			return false
		}
		env.pseen[prod.Pos()] = true
		return adminErrMarked(prod, env)
	case *ast.SelectorExpr:
		// gorm 句柄的 .Error 字段是未标记原错。
		return false
	case *ast.CallExpr:
		if id, ok := node.Fun.(*ast.Ident); ok && (id.Name == "markRepoError" || id.Name == "batchFailureErr") {
			return true
		}
		if adminRepoRootedCall(node) {
			return false
		}
		if isErrorConstructor(node) {
			for _, arg := range node.Args {
				if adminErrTainted(arg, adminFreshEnv(env)) && !adminErrMarked(arg, adminFreshEnv(env)) {
					return false
				}
			}
			return true
		}
		return adminCalleeReturnsMarked(node, env)
	case *ast.CompositeLit:
		for _, elt := range node.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				// F2-X-NEW-01 / F4-X-NEW-01：cause 字段不进 Error()
				// 文本——forwardDeleteDisclosureError.Error() 只返回
				// msg，cause 仅供 Unwrap/日志。cause 可以被标记：
				// 生产上它经常已标记（deleteForwardByID 自 2.1.34
				// 起返回 markRepoError 包装的错）；batchFailureErr
				// 先认 *forwardDeleteDisclosureError 型、原样返回
				// errors.New(de.msg)，批量保留披露全文，标记与否不
				// 改变披露去留。门跳过 cause 只因它不进入 Error()
				// 文本，与标记与否无关。
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "cause" {
					continue
				}
				if adminErrTainted(kv.Value, adminFreshEnv(env)) && !adminErrMarked(kv.Value, adminFreshEnv(env)) {
					return false
				}
				continue
			}
			if adminErrTainted(elt, adminFreshEnv(env)) && !adminErrMarked(elt, adminFreshEnv(env)) {
				return false
			}
		}
		return true
	}
	return false
}

// adminCalleeReturnsMarked 报告同包被调函数的错误返回是否全部已
// 标记（或无仓储来源）：任一 return 的错误位「仓储来源且未标记」
// 即未标记。深度上限与防环与 adminExpandCallee 同口径；resultIndex
// 有值时只看该位（与 adminErrTainted 的 Ident 分支同形：多值赋
// 值的非末位结果按文本口径），否则看末位（Go 惯例 error 居末）。
func adminCalleeReturnsMarked(call *ast.CallExpr, env adminTaintEnv, resultIndex ...int) bool {
	if env.depth >= 6 {
		return false
	}
	key := adminCalleeKey(call)
	if key == "" || env.visited[key] {
		return false
	}
	cd, ok := env.decls[key]
	if !ok || cd.decl.Body == nil {
		return false
	}
	env.visited[key] = true
	defer delete(env.visited, key)
	child := env.child(cd.decl.Body, adminBindParams(cd, call, env.body))
	marked := true
	ast.Inspect(cd.decl.Body, func(m ast.Node) bool {
		if !marked {
			return false
		}
		ret, ok := m.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			return true
		}
		index := len(ret.Results) - 1
		if len(resultIndex) > 0 {
			index = resultIndex[0]
		}
		if index < 0 || index >= len(ret.Results) {
			return true
		}
		res := ret.Results[index]
		if len(resultIndex) > 0 {
			if adminTextTainted(res, adminFreshEnv(child)) && !adminErrMarked(res, adminFreshEnv(child)) {
				marked = false
				return false
			}
		} else {
			if adminErrTainted(res, adminFreshEnv(child)) && !adminErrMarked(res, adminFreshEnv(child)) {
				marked = false
				return false
			}
		}
		return true
	})
	return marked
}

// adminGoverningProducer 是 governingProducer 的管理员门本地版，
// 多一条自引用跳过：use 落在本次赋值语句内时（err =
// fmt.Errorf("%w", err) 的 RHS 读旧值），本次赋值不是该 use 的
// 生产者，取上一次赋值。共享版按源码位置取最近一次，会把自引用
// 重赋值当成生产者、再被 pseen 当环掐掉，造成漏报——:317 的两条
// deleteTunnelAndCleanupWithOutcome 失败返回（processTunnelDeleteWithForwards
// :511/:528 的 err = fmt.Errorf("%w；%s", err, ...) 后 return err）
// 即因此隐身。闭包捕获外层变量的形态下本规则会取上一次赋值（闭
// 包执行在赋值之后、本应见新值），是已知近似：本门内闭包中转只
// 走形参（adminClosureCallArgs），无捕获外层错误标识符的形态。
func adminGoverningProducer(body *ast.BlockStmt, name string, before token.Pos) ast.Expr {
	var best *ast.AssignStmt
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || as.Pos() >= before {
			return true
		}
		if as.Pos() <= before && before < as.End() {
			return true
		}
		for _, lhs := range as.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
				if best == nil || as.Pos() > best.Pos() {
					best = as
				}
			}
		}
		return true
	})
	if best == nil {
		return nil
	}
	for i, lhs := range best.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
			if len(best.Rhs) == len(best.Lhs) {
				return best.Rhs[i]
			}
			if len(best.Rhs) == 1 {
				return best.Rhs[0]
			}
			return nil
		}
	}
	return nil
}

// adminTextTainted 判定字符串表达式是否可能含仓储错误文本：
// `.Error()` 的接收者是污染错误值；Sprintf／Sprint／Join／
// append／`+` 任一操作数含仓储错误文本；同包被调 return 的文本
// （参数绑定）；标识符按主导赋值递归。
func adminTextTainted(e ast.Expr, env adminTaintEnv) bool {
	for {
		paren, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = paren.X
	}
	switch node := e.(type) {
	case *ast.BasicLit:
		return false
	case *ast.Ident:
		if bound, ok := env.bind[node.Name]; ok {
			child := env
			child.body = bound.body
			child.bind = map[string]adminBoundExpr{}
			for k, v := range env.bind {
				if k != node.Name {
					child.bind[k] = v
				}
			}
			return adminTextTainted(bound.expr, child)
		}
		prod := adminGoverningProducer(env.body, node.Name, node.Pos())
		if prod == nil {
			// 闭包形参（F2-X-NEW-01，与 adminErrTainted 同形）：
			// 任一调用点实参含仓储文本即污染。
			if litPos, cargs, ok := adminClosureCallArgs(env.body, node.Name, node.Pos()); ok && !env.pseen[litPos] {
				env.pseen[litPos] = true
				for _, a := range cargs {
					if adminErrTainted(a, env) || adminTextTainted(a, env) {
						return true
					}
				}
			}
			return false
		}
		if env.pseen[prod.Pos()] {
			return false
		}
		if adminGuardedRepositoryError(env.body, node.Name, node.Pos()) {
			return false
		}
		if index := adminProducerResultIndex(env.body, node.Name, prod); index >= 0 {
			if call, ok := prod.(*ast.CallExpr); ok {
				return adminExpandCallee(call, env, adminTextTainted, index)
			}
		}
		env.pseen[prod.Pos()] = true
		return adminTextTainted(prod, env)
	case *ast.CallExpr:
		if id, ok := node.Fun.(*ast.Ident); ok && (id.Name == "pushFailureMsg" || id.Name == "batchFailureErr") {
			// Both helpers remove repository errors and retain operational
			// errors. Their storage/operational split has fault-injection tests.
			return false
		}
		if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
			// err.Error()：文本污染 ＝ 接收者错误值污染。
			return adminErrTainted(sel.X, env)
		}
		if chain := selectorChain(node.Fun); len(chain) == 2 {
			switch {
			case chain[0] == "fmt" && (chain[1] == "Sprintf" || chain[1] == "Sprint" || chain[1] == "Sprintln" || chain[1] == "Errorf"):
				for _, arg := range node.Args {
					if adminErrTainted(arg, env) || adminTextTainted(arg, env) {
						return true
					}
				}
				return false
			case chain[0] == "strings" && chain[1] == "Join":
				for _, arg := range node.Args {
					if adminErrTainted(arg, env) || adminTextTainted(arg, env) {
						return true
					}
				}
				return false
			}
		}
		if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "append" {
			for _, arg := range node.Args {
				if adminErrTainted(arg, env) || adminTextTainted(arg, env) {
					return true
				}
			}
			return false
		}
		return adminExpandCallee(node, env, adminTextTainted)
	case *ast.BinaryExpr:
		return adminErrTainted(node.X, env) || adminTextTainted(node.X, env) ||
			adminErrTainted(node.Y, env) || adminTextTainted(node.Y, env)
	case *ast.CompositeLit:
		for _, elt := range node.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if adminErrTainted(kv.Value, env) || adminTextTainted(kv.Value, env) {
					return true
				}
				continue
			}
			if adminErrTainted(elt, env) || adminTextTainted(elt, env) {
				return true
			}
		}
		return false
	}
	return false
}

// ── 扫描 ──────────────────────────────────────────────

// adminRawSite 是一处违规点：文件、行、所属入口。
type adminRawSite struct {
	file string
	line int
	fn   string
}

// adminRawErrorSites 返回函数体内全部「response.Err／ErrDefault
// 且消息实参含仓储错误文本」的调用点、「appendBatchFailureReason
// 的 reason 实参含仓储错误文本」的调用点（F1-B1-NEW-01：批量 Reason
// 通道同样是回面，reason 不经 batchFailureErr 净化），以及
// 「appendBatchFailure 的 err 实参含未标记的仓储错误文本」的调用点
// （F2-X-NEW-01：batchFailureErr 只泛化已标记错误，未标记的 gorm
// 原错原样进 Reason；违规当且仅当仓储来源且未标记）。
// Err 的消息在下标 1、ErrDefault 的消息在下标 0、
// appendBatchFailureReason 的 reason 在下标 3、appendBatchFailure
// 的 err 在下标 3。
func adminRawErrorSites(fset *token.FileSet, decls map[string]*handlerDecl, hd *handlerDecl) []adminRawSite {
	var sites []adminRawSite
	body := hd.decl.Body
	if body == nil {
		return sites
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if sel, ok := lit.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "R" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "response" {
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok || key.Name != "Msg" {
							continue
						}
						env := adminTaintEnv{decls: decls, body: body, visited: map[string]bool{}, pseen: map[token.Pos]bool{}, bind: map[string]adminBoundExpr{}}
						if adminTextTainted(kv.Value, env) {
							sites = append(sites, adminRawSite{file: filepath.Base(hd.file), line: fset.Position(kv.Pos()).Line, fn: declKey(hd.decl)})
						}
					}
				}
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		// F1-B1-NEW-01：批量 Reason 通道——appendBatchFailureReason 的
		// reason 实参（下标 3）含仓储错误文本即违规（nodeUpdateOrder
		// :3248 的 "更新节点排序失败："+err.Error() 即此形态）。
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "appendBatchFailureReason" {
			if len(call.Args) >= 4 {
				env := adminTaintEnv{decls: decls, body: body, visited: map[string]bool{}, pseen: map[token.Pos]bool{}, bind: map[string]adminBoundExpr{}}
				if adminTextTainted(call.Args[3], env) {
					sites = append(sites, adminRawSite{
						file: filepath.Base(hd.file),
						line: fset.Position(call.Pos()).Line,
						fn:   declKey(hd.decl),
					})
				}
			}
			return true
		}
		// F2-X-NEW-01：批量 err 通道——appendBatchFailure 的 err
		// 实参（下标 3）含未标记的仓储错误文本即违规（tunnelUpdateOrder
		// :5553 的裸 err 即此形态）。batchFailureErr(...) 包装本身
		// 计已净化（谓词的已知局限，见文件头）；源头已标记或业务／
		// agent 错不违规。污染与标记两道各用新鲜集（见 adminFreshEnv）。
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "appendBatchFailure" {
			if len(call.Args) >= 4 {
				env := adminTaintEnv{decls: decls, body: body, visited: map[string]bool{}, pseen: map[token.Pos]bool{}, bind: map[string]adminBoundExpr{}}
				if adminErrTainted(call.Args[3], env) && !adminErrMarked(call.Args[3], adminFreshEnv(env)) {
					sites = append(sites, adminRawSite{
						file: filepath.Base(hd.file),
						line: fset.Position(call.Pos()).Line,
						fn:   declKey(hd.decl),
					})
				}
			}
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != "response" {
			return true
		}
		var msg ast.Expr
		switch sel.Sel.Name {
		case "Err":
			if len(call.Args) < 2 {
				return true
			}
			msg = call.Args[1]
		case "ErrDefault":
			if len(call.Args) < 1 {
				return true
			}
			msg = call.Args[0]
		default:
			return true
		}
		env := adminTaintEnv{decls: decls, body: body, visited: map[string]bool{}, pseen: map[token.Pos]bool{}, bind: map[string]adminBoundExpr{}}
		if adminTextTainted(msg, env) {
			sites = append(sites, adminRawSite{
				file: filepath.Base(hd.file),
				line: fset.Position(call.Pos()).Line,
				fn:   declKey(hd.decl),
			})
		}
		return true
	})
	return sites
}

// adminRawErrorViolations 在给定声明集与管理员入口集上跑齐谓词，
// 返回全部违规（点名路由、函数、文件行）。入口体＋一层同包被调
// 体同扫。
func adminRawErrorViolations(decls map[string]*handlerDecl, entries map[string]string) []string {
	entryFns := map[string][]string{} // fn -> patterns
	for pattern, fn := range entries {
		entryFns[fn] = append(entryFns[fn], pattern)
	}
	seen := map[string]bool{}
	var violations []string
	checkBody := func(patterns []string, owner string, hd *handlerDecl) {
		for _, site := range adminRawErrorSites(hd.fset, decls, hd) {
			key := fmt.Sprintf("%s:%d", site.file, site.line)
			if seen[key] {
				continue
			}
			seen[key] = true
			violations = append(violations, fmt.Sprintf(
				"admin route %v handler %s (%s:%d) returns warehouse-sourced error text (response.Err/ErrDefault, appendBatchFailureReason reason, or appendBatchFailure err with unmarked repository-tainted text) — log it server-side and return a generic message (R2-F4-01 gate; batch Reason channel: F1-B1-NEW-01; batch err channel: F2-X-NEW-01)",
				patterns, owner, site.file, site.line))
		}
	}
	for fn, patterns := range entryFns {
		sort.Strings(patterns)
		hd, ok := decls["Handler."+fn]
		if !ok {
			violations = append(violations, fmt.Sprintf("admin entry function %q (routes %v) not found in handler package", fn, patterns))
			continue
		}
		checkBody(patterns, fn, hd)
		// 一层同包被调：防经手 helper 中转直出。
		for callee := range directCallees(hd.decl.Body) {
			if callee == "Handler."+fn {
				continue
			}
			if cd, ok := decls[callee]; ok {
				checkBody(patterns, fn+"→"+callee, cd)
			}
		}
	}
	sort.Strings(violations)
	return violations
}

func TestAdminRawErrorGate(t *testing.T) {
	backendRoot := filepath.Join("..", "..", "..")
	entries := adminRouteEntryFns(t, backendRoot)
	decls := collectHandlerDecls(t, backendRoot)
	violations := adminRawErrorViolations(decls, entries)
	for _, v := range violations {
		t.Error(v)
	}
	// 推导基数下限：管理员路由现行 136 条；提取口径损坏（漏注册
	// 形态）致推导集缩水即红，门不得以小集合假绿。
	if len(entries) < 100 {
		t.Fatalf("gate: admin routes derived = %d, want >= 100 — extraction caliber broken", len(entries))
	}
	t.Logf("admin raw-error gate: %d admin routes derived, %d handler declarations indexed, %d violations", len(entries), len(decls), len(violations))
}

// TestAdminRawErrorGateSynthetic 是门的合成变异自检：谓词必须逮
// 住直出／Sprintf 插值／異名变量／被调转手／tx 字段／消息变量／
// markRepoError 透明包装／errString 文本透传／批量 Reason 直拼／
// 深层信封／分支守卫／重赋值守卫／批量 err 直传／批量 err %w 包
// 装／闭包中转直传十五形态，对合规形态（记日志＋通用文案）、校验
// 错形态、固定 403 文案、批量固定文案、源头已标记的批量 err 直传、
// 批量业务错、闭包内已净化、带标记 cause 的转发清理披露错直传
// （F3-X-NEW-01）与 appendBatchFailure 净化槽保持沉默——任
// 一不符即门退化、当场报红。本测试在基线树上必须全绿（谓词本
// 身成立的证明，与真实门在基线树上红 176 处对照）。
func TestAdminRawErrorGateSynthetic(t *testing.T) {
	src := `package handler

import (
	"fmt"
	"log"
	"net/http"

	"go-backend/internal/http/response"
)

type repoSvc struct{}

func (repoSvc) Lookup(id int) (string, error) { return "", nil }
func (repoSvc) BeginTx() txSvc                { return txSvc{} }

type txSvc struct{ Error error }

func (txSvc) Commit() txSvc { return txSvc{} }

type Handler struct{ repo repoSvc }

func markRepoError(err error) error {
	if err == nil {
		return nil
	}
	return err
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// F1-B1-NEW-01：批量 Reason 通道桩。appendBatchFailureReason 不净化
// reason 实参。F2-X-NEW-01：appendBatchFailure 经内置 batchFailureErr
// 泛化，但只泛化已标记错误——未标记的仓储原错原样进 Reason，故其
// err 实参同样在扫描面内（见本文件头注释）。
type batchFailureDetail struct{ ID int64; Name string; Reason string }

func appendBatchFailureReason(failures []batchFailureDetail, id int64, name, reason string) []batchFailureDetail {
	return append(failures, batchFailureDetail{ID: id, Name: name, Reason: reason})
}

func appendBatchFailure(failures []batchFailureDetail, id int64, name string, err error) []batchFailureDetail {
	return append(failures, batchFailureDetail{ID: id, Name: name, Reason: batchFailureErr(err).Error()})
}

func batchFailureErr(err error) error { return err }

// F3-X-NEW-01：转发级联删除披露错桩。msg 为定型披露（只含已删汇
// 总，不含仓储原文），cause 只供日志与 Unwrap；Error() 只回 msg。
type forwardDeleteDisclosureError struct {
	msg   string
	cause error
}

func (e *forwardDeleteDisclosureError) Error() string { return e.msg }
func (e *forwardDeleteDisclosureError) Unwrap() error { return e.cause }

func parseLimit() error { return fmt.Errorf("流量限制不能小于0") }

func (h *Handler) loadThing(id int) (string, error) { return h.repo.Lookup(id) }

func (h *Handler) loadMarked(id int) (string, error) {
	_, err := h.repo.Lookup(id)
	if err != nil {
		return "", markRepoError(err)
	}
	return "", nil
}

func (h *Handler) pubRepoDirect(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
}

func (h *Handler) pubSprintf(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("lookup failed: %v", err)))
		return
	}
}

func (h *Handler) pubAlias(w http.ResponseWriter, r *http.Request) {
	_, lookupErr := h.repo.Lookup(1)
	if lookupErr != nil {
		response.WriteJSON(w, response.Err(-2, lookupErr.Error()))
		return
	}
}

func (h *Handler) pubCallee(w http.ResponseWriter, r *http.Request) {
	_, err := h.loadThing(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
}

func (h *Handler) pubTx(w http.ResponseWriter, r *http.Request) {
	tx := h.repo.BeginTx()
	if err := tx.Commit().Error; err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
}

func (h *Handler) pubMsgVar(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		msg := err.Error()
		response.WriteJSON(w, response.Err(-2, msg))
		return
	}
}

func (h *Handler) pubMarkRepo(w http.ResponseWriter, r *http.Request) {
	_, err := h.loadMarked(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
}

func (h *Handler) pubErrString(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, errString(err)))
		return
	}
}

func (h *Handler) pubBatchReason(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		appendBatchFailureReason(nil, 7, "", "更新节点排序失败："+err.Error())
		return
	}
}

func (h *Handler) pubBatchClean(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		log.Printf("pubBatchClean: lookup failed: %v", err)
		appendBatchFailureReason(nil, 7, "", "更新节点排序失败，请稍后重试")
		return
	}
}

func (h *Handler) pubBatchSanitized(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		appendBatchFailure(nil, 7, "", batchFailureErr(markRepoError(err)))
		return
	}
}

// F2-X-NEW-01：批量 err 通道三形态必抓——裸 err 直传、%w 包装直
// 传、闭包中转直传；源头已标记的直传、业务错直传、闭包内已净化
// 三形态必沉默（与 mutations.go:5589／:5608／kernel.go:2732 同形）。
func (h *Handler) pubBatchLeak(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		appendBatchFailure(nil, 7, "", err)
		return
	}
}

func (h *Handler) pubBatchLeakWrap(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		appendBatchFailure(nil, 7, "", fmt.Errorf("隧道删除失败：%w", err))
		return
	}
}

func (h *Handler) pubBatchMarkedHelper(w http.ResponseWriter, r *http.Request) {
	_, err := h.loadMarked(1)
	if err != nil {
		appendBatchFailure(nil, 7, "", err)
		return
	}
}

func (h *Handler) pubBatchBusiness(w http.ResponseWriter, r *http.Request) {
	if err := parseLimit(); err != nil {
		appendBatchFailure(nil, 7, "", err)
		return
	}
}

func (h *Handler) pubBatchClosureLeak(w http.ResponseWriter, r *http.Request) {
	failureErr := func(id int64, name string, err error) batchFailureDetail {
		return appendBatchFailure(nil, id, name, err)[0]
	}
	_, err := h.repo.Lookup(1)
	if err != nil {
		failureErr(7, "", err)
		return
	}
}

func (h *Handler) pubBatchClosureClean(w http.ResponseWriter, r *http.Request) {
	failureErr := func(id int64, name string, err error) batchFailureDetail {
		return appendBatchFailure(nil, id, name, batchFailureErr(markRepoError(err)))[0]
	}
	_, err := h.repo.Lookup(1)
	if err != nil {
		failureErr(7, "", err)
		return
	}
}

// F3-X-NEW-01：带标记 cause 的转发清理披露错经批量汇点——生产形态
// （deleteForwardByID 的 cause 自 2.1.34 起已标记）。披露 msg 本身
// 不含仓储原文，batchFailureErr 认型原样保留 msg，故直传批量汇点
// 不是泄漏，门须保持沉默（复合字面量判定跳过 cause 字段；被调函数
// 返回的披露错同理）。
func (h *Handler) cleanupDisclosureMarked() error {
	_, err := h.repo.Lookup(1)
	if err != nil {
		return &forwardDeleteDisclosureError{msg: "转发 X 数据库删除失败，隧道未删除；已删除 2 条转发", cause: markRepoError(err)}
	}
	return nil
}

func (h *Handler) pubBatchDisclosureMarked(w http.ResponseWriter, r *http.Request) {
	if err := h.cleanupDisclosureMarked(); err != nil {
		appendBatchFailure(nil, 7, "", err)
		return
	}
}

func (h *Handler) pubClean(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		log.Printf("pubClean: lookup failed: %v", err)
		response.WriteJSON(w, response.Err(-2, "Internal error"))
		return
	}
}

func (h *Handler) pubValidation(w http.ResponseWriter, r *http.Request) {
	if err := parseLimit(); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
}

func (h *Handler) pub403(w http.ResponseWriter, r *http.Request) {
	response.WriteJSON(w, response.Err(403, "无权限"))
}

func (h *Handler) deep1() error { return h.deep2() }
func (h *Handler) deep2() error { return h.deep3() }
func (h *Handler) deep3() error { return h.deep4() }
func (h *Handler) deep4() error { _, err := h.repo.Lookup(1); return err }
func (h *Handler) pubDeepEnvelope(w http.ResponseWriter, r *http.Request) {
    err := h.deep1()
    response.WriteJSON(w, response.R{Code:0,Msg:"saved but " + err.Error()})
}
func (h *Handler) pubGuarded(w http.ResponseWriter, r *http.Request) {
    _, err := h.repo.Lookup(1)
    if respondInternalIfRepoError(w,"lookup",err) { return }
    response.WriteJSON(w,response.R{Msg:err.Error()})
}
func (h *Handler) pubBranchGuard(w http.ResponseWriter, r *http.Request) {
    _, err := h.repo.Lookup(1)
    if r.Method == "POST" { if respondInternalIfRepoError(w,"lookup",err) { return } }
    response.WriteJSON(w,response.R{Msg:err.Error()})
}
func (h *Handler) pubReassignedGuard(w http.ResponseWriter, r *http.Request) {
    _, err := h.repo.Lookup(1)
    if respondInternalIfRepoError(w,"lookup",err) { return }
    _, err = h.repo.Lookup(2)
    response.WriteJSON(w,response.R{Msg:err.Error()})
}
func (h *Handler) adminRaw(w http.ResponseWriter, r *http.Request) {
	_, err := h.repo.Lookup(1)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "synthetic_admin.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	decls := map[string]*handlerDecl{}
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			decls[declKey(fd)] = &handlerDecl{file: "synthetic_admin.go", fset: fset, decl: fd}
		}
	}
	entries := map[string]string{
		"/pub/repo":        "pubRepoDirect",
		"/pub/sprintf":     "pubSprintf",
		"/pub/alias":       "pubAlias",
		"/pub/callee":      "pubCallee",
		"/pub/tx":          "pubTx",
		"/pub/msgvar":      "pubMsgVar",
		"/pub/markrepo":    "pubMarkRepo",
		"/pub/errstring":   "pubErrString",
		"/pub/clean":       "pubClean",
		"/pub/valid":       "pubValidation",
		"/pub/deep":        "pubDeepEnvelope",
		"/pub/guarded":     "pubGuarded",
		"/pub/branch":      "pubBranchGuard",
		"/pub/reassigned":  "pubReassignedGuard",
		"/pub/403":         "pub403",
		"/pub/batchreason": "pubBatchReason",
		"/pub/batchclean":  "pubBatchClean",
		"/pub/batchsan":    "pubBatchSanitized",
		"/pub/batchleak":   "pubBatchLeak",
		"/pub/batchwrap":   "pubBatchLeakWrap",
		"/pub/batchmarked": "pubBatchMarkedHelper",
		"/pub/batchbiz":    "pubBatchBusiness",
		"/pub/batchclos":   "pubBatchClosureLeak",
		"/pub/batchclosok": "pubBatchClosureClean",
		"/pub/batchdisc":   "pubBatchDisclosureMarked",
	}
	violations := adminRawErrorViolations(decls, entries)
	joined := strings.Join(violations, "\n")
	for _, want := range []string{"pubRepoDirect", "pubSprintf", "pubAlias", "pubCallee", "pubTx", "pubMsgVar", "pubMarkRepo", "pubErrString", "pubDeepEnvelope", "pubBranchGuard", "pubReassignedGuard", "pubBatchReason", "pubBatchLeak", "pubBatchLeakWrap", "pubBatchClosureLeak"} {
		if !strings.Contains(joined, want) {
			t.Errorf("synthetic admin gate must name %q; violations: %v", want, violations)
		}
	}
	for _, quiet := range []string{"pubClean", "pubValidation", "pub403", "adminRaw", "pubGuarded", "pubBatchClean", "pubBatchSanitized", "pubBatchMarkedHelper", "pubBatchBusiness", "pubBatchClosureClean", "pubBatchDisclosureMarked"} {
		if strings.Contains(joined, quiet) {
			t.Errorf("synthetic admin gate must stay silent on %q; violations: %v", quiet, violations)
		}
	}
	if len(violations) != 15 {
		t.Errorf("synthetic admin gate violations = %d, want exactly 15: %v", len(violations), violations)
	}
}
