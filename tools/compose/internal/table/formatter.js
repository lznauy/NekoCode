header => {
    const columns = header.split("\t");
    globalThis.tools.tsv = rows => {
        if (!Array.isArray(rows)) throw TypeError("tools.tsv requires an array of row objects");
        const lines = [header];
        let length = header.length;
        for (let i = 0; i < rows.length; i++) {
            const row = rows[i];
            if (!row || typeof row !== "object" || Array.isArray(row))
                throw TypeError("tools.tsv expected an object at row " + (i + 1));
            const cells = columns.map(column => {
                const value = Object.hasOwn(row, column) ? row[column] : undefined;
                if (typeof value !== "string" && typeof value !== "boolean" && !Number.isFinite(value))
                    throw TypeError("tools.tsv missing or invalid field " + column + " at row " + (i + 1));
                const text = String(value);
                if (!text.trim() || /[\t\r\n\x00]/.test(text))
                    throw TypeError("tools.tsv blank or multiline field " + column + " at row " + (i + 1));
                length += 1 + text.length;
                if (length > 262144) throw RangeError("table exceeds 256 KiB");
                return text;
            });
            lines.push(cells.join("\t"));
        }
        const table = lines.join("\n");
        // A UTF-16 unit needs at most three UTF-8 bytes. Most small tables fit directly.
        if (length * 3 > 262144) {
            let bytes = 0;
            for (const ch of table) {
                const code = ch.codePointAt(0);
                bytes += code < 128 ? 1 : code < 2048 ? 2 : code < 65536 ? 3 : 4;
                if (bytes > 262144) throw RangeError("table exceeds 256 KiB");
            }
        }
        return table;
    };
}
