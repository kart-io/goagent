# 可复用退款业务保护

`refund.Service` 从退款恢复案例提取，只依赖标准库与 `github.com/kart-io/goagent/errors`。宿主注入 `Store`、`Authorizer`、`Policy` 和 `Issuer`，缺少任一项拒绝执行。

- `Existing` / `Register`：业务 RequestID 去重，同 ID 不同订单或金额报错。重试保留首次审查的事实与期限。
- `OnRegister`（可选）：`Register` 新插入申请后在同一事务内调用，用于写入与申请同生共灭的业务记录（如争议判定、登记序号）；返回错误时整个事务回滚、`Register` 返回该错误，同一申请 ID 重复登记时不调用，为 nil 时行为不变。
- `Approve`：核对注册快照、授权、到期时间、当前订单版本和全部金额/币种/交付事实。
- `Refund`：先返回已提交回执；新效果重新检查授权与事实，在同一事务内检查累计退款额度，再调用 `Issuer` 取得回执并写入。`Issuer` 出错或返回空回执时事务回滚；已有回执时不调用。提交失败不返回成功回执。

`Store.Transaction` 必须跨请求、跨连接串行化同一订单的写入，回调失败回滚，成功后原子提交。仅锁 RequestID 不够，因为不同请求可能退款同一订单。`Transaction` 的缺失记录统一返回 `refund.ErrRefundNotFound`，存储必须有业务请求和回执唯一约束。[SQLite 适配器](https://github.com/kart-io/goagent-examples/blob/main/workflow/refund-recovery/ledger.go)使用即时写事务；原有跨进程崩溃和并发超额测试继续覆盖此接口。

```go
service := &refund.Service{
    Store: repository,
    Authorizer: refund.AuthorizeFunc(authorizeAuthenticatedPrincipal),
    Policy: checkBusinessRefundPolicy,
    Issuer: issueLedgerReceipt,
}
registered, err := service.Register(ctx, reviewedRequest)
if err != nil { return err }
if err := service.Approve(ctx, registered, authenticatedPrincipalID); err != nil { return err }
receipt, err := service.Refund(ctx, workflow.DurableKey(ctx), registered)
```

宿主必须先认证调用者，授权策略负责权限与订单归属；租户的请求 ID 和订单 ID 应在宿主命名空间内唯一。`Policy` 决定退款期限等业务条件，组件固定执行正金额、币种、有效版本、审批过期和事实一致性检查。审核期限由可信宿主生成，不能直接使用用户提交的期限。现有案例仍注入七天合成规则与 `demo-reviewer`，不代表接入真实身份系统。

这是**本地事务效果账本**，不调用支付网关。回执由宿主的 `Issuer` 在事务内签发，本包不生成回执；事务回滚会丢弃回执，所以 `Issuer` 不能执行远程扣款等不可回滚的效果。真实支付必须通过支付方业务幂等键和对账/补偿协议接入，不能在 SQL 事务中随意加入不可回滚的远程扣款。

运行验证：

```sh
go test -race ./workflow/refund
# 退款案例位于 goagent-examples 仓库，在其根目录运行
go test -race ./workflow/refund-recovery
```
