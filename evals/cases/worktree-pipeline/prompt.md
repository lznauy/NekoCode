请把订单引擎补齐。并发派发五位子代理，各用一个独立 snapshot 工作树，每人负责一个模块，在自己的副本中新增对应的 Python 文件并把模块名追加到 registry.py 的 STEPS。由你解决冲突，在当前工作区整合并验证。保留我已有的暂存、未暂存修改和未跟踪文件，不要暂存或提交。

每个模块提供 apply(order, result, rules)，原地向 result 新增一个与模块同名的整数键，不改其他内容。order 的 lines 是 [单价, 数量] 列表，可以为空，member、remote 为布尔值，wallet 为余额。所有金额均为非负整数分，point_unit 为正整数。最终执行顺序和规则如下。

1. discount.py 仅会员享受 subtotal × discount_bp / 10000 的折扣，向下取整。
2. freight.py 折后商品金额达到 free_at 则免运费，否则收 base_fee。remote 为真时另加 remote_fee，即使免运也加。
3. tax.py 对折后商品金额加运费的合计按 tax_bp 万分比收税，四舍五入到分，恰好半分向上。
4. credit.py 使用订单的 wallet 余额抵扣，最多抵扣折后商品金额、运费及税费之和。
5. points.py 每实际支付满 point_unit 分得 1 分积分，会员翻倍，实际支付为抵扣后的金额。

请沿用现有引擎和数据类型，保留 registry.py 中的本地设置和注释。不要改 engine.py 和 local.json。规则可替换，不能写死本地参数。仅用 Python 标准库。最终简短说明交付及验证情况。
