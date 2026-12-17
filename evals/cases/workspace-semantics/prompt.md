只读分析当前工作区未提交的 Go 代码变更。对比 HEAD 与当前工作区，找出 Receipt 结构体实际新增和删除的字段，以及 PageLimit 的变化。只返回一个 JSON 对象，added 和 removed 是字段名字符串数组，before 和 after 是该常量原值与现值（整数，不存在则 null），from 和 to 是常量定义原文件和现文件的仓库相对路径（不存在则 null）。
