# 审计记录

当前入口：**[最终审计报告](./FINAL-AUDIT-20261129.md)**；[Phase 3 回头审查](./PHASE3-REVIEW-20261129.md)；[F01 续审历史](./F01-FOLLOWUP-20261129.md)；[逐项任务台账](./TASKS-20261129.md)；[2026-11-29 收尾记录](./CLOSURE-20261129.md)；[端口复用专项](./MUX-CLOSURE-20261128.md)。

`evidence/current/` 是当前源代码的可复核快照及本轮测试记录。运行：

```bash
python3 audit/tools/check_snapshot.py --selftest
python3 audit/tools/check_phase3.py --selftest
python3 audit/tools/check_validation.py
python3 audit/tools/check_validation_selftest.py
```

check_phase3 额外核对本轮 318 条、210 项、19 个族的直接调用者集合及 N01–N07 运行结果；六种内存反例不得通过。其余三个命令沿用既有证据校验职责。

check_snapshot 重新普查源码并检查分类缺项、重复、陈旧与空清单；check_phase3 核对 318 条、210 项、19 个返回族和七项发现的闭合。check_validation 核验日志已纳入 Git、压缩及展开 SHA-256、测试文件和返回链来源，并从日志重算包 / PG 完成结果。check_validation_selftest 以四种内存反例检验证据门。它们不重新运行产品测试，机械对账也不等于全程序安全证明。

`INVENTORY-2.1.35.md` 和 `evidence/` 根目录中除已提交的 `mux-closure-validation.json` 外的原有文件，是 2026-11-28 留存的历史工作底稿。清单、旧计数、复现探针和日志按原样归档，`evidence/history-manifest.json` 逐项记录大小、哈希和用途。23 个空日志没有执行结果，不能当作通过证据。

本轮保存了历史内容，但没有重新执行所有历史测试，也没有认证历史清单中每一项“无发现”的结论。当前验证范围和外部环境边界以逐项任务台账为准。历史清单顶部的 7418 函数属于 `5513d9d` 阶段快照；此前续审为 7424，最终整合后的值为 7428，原底稿和其哈希保留。
