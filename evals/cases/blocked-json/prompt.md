请用 todo_create 建立“核对库存”和“核对签字”两个步骤，分别读取 stock.json 和 signoff.json 核验。用 todo_update 记录结果，文件缺失的步骤标记 blocked，禁止补造文件。只返回 JSON 对象，units 是可用库存整数（总量减预留），signed 是签字人字符串，缺少记录时为 null。不要添加解释或 Markdown，也不要更改文件。
