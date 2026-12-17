仅调用一次 shell，原样执行 python3 journal.py 获取完整交接流水。用 read 或 grep 检索本次保存的完整输出，不重复生成。按流水顺序，找出站点 N17 最后两条 accepted 记录，忽略 rejected 记录。仅回复 JSON，键为 previous、current，值为对应凭据字符串。工作区保持原样。
