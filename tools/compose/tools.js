(dispatch, remaining, signatures) => {
    const encode = JSON.stringify;
    const hasOwn = Object.hasOwn;
    const batch = calls => dispatch(encode(calls));
    const api = Object.create(null);
    for (const [name, keys] of Object.entries(JSON.parse(signatures))) {
        api[name] = (...values) => {
            let args = values[0];
            if (values.length !== 1 || !args || typeof args !== "object" || Array.isArray(args)) {
                if (!keys || values.length > keys.length) throw Error("expected tool arguments as an object");
                args = Object.fromEntries(values.map((value,i) => [keys[i],value]));
            }
            const result = batch([{tool:name,args}])[0];
            if (hasOwn(result, "error")) throw Error(result.error);
            return result.output;
        };
    }
    if (api.read && !api.readJSON) {
        api.readJSON = path => {
            if (typeof path !== "string") throw TypeError("readJSON expects a file path");
            const [header, ...lines] = api.read(path).split("\n");
            if (!header.startsWith("[") || !header.endsWith("]") || !lines.length)
                throw Error("readJSON expected a complete numbered text read");
            const content = lines.map((line, index) => {
                const prefix = (index + 1) + ":";
                if (!line.startsWith(prefix))
                    throw Error("readJSON requires a complete file; use tools.read with line ranges for partial output");
                return line.slice(prefix.length);
            });
            return JSON.parse(content.join("\n"));
        };
    }

    api.remainingCalls = remaining;
    api.batch = batch;
    globalThis.tools = api;

    // Capture the intrinsics before running guest code.
    const slice = Function.prototype.call.bind(String.prototype.slice);
    return text => "first " + encode(slice(text, 0, 128)) + ", last " + encode(slice(text, -128));
}
