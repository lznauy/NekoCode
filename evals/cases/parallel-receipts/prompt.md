请同时委派三位不同的只读执行者，分别核对 east.txt、west.txt、north.txt 三条交接记录。每位执行者只用 read，先读自己的入口，再读其中 next 指向的回执，以回执中的 code 为准。不要修改文件。汇总后只返回一个 JSON 对象，键为 east、west、north，值为各自的最终回执编号字符串。
