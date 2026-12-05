(async (catalog, source) => {
    "use strict";
    const host = globalThis.__mint_host;
    delete globalThis.__mint_host;
    const stringify = JSON.stringify;
    const parse = JSON.parse;
    const namespaces = Object.create(null);
    for (const {source, name, alias} of catalog ?? []) {
        const scope = namespaces[source] ??= Object.create(null);
        scope[name] = async (args = {}) => parse(host(alias, stringify(args)));
    }
    for (const scope of Object.values(namespaces)) Object.freeze(scope);
    Object.defineProperty(globalThis, "tools", {value: Object.freeze(namespaces)});

    Object.defineProperty(globalThis, "emitPartial", {
        value: (value) => {
            let encoded;
            try {
                encoded = stringify(value);
            } catch {
                return false;
            }
            return typeof encoded === "string" && host("$partial", encoded) === "true";
        },
    });
    const log = (...values) => host("", values.map(value => String(value)).join(" "));
    Object.defineProperty(globalThis, "console", {value: Object.freeze({log, warn: log, error: log})});
    const fn = Function('"use strict"; return (\n' + source + '\n);')();
    if (typeof fn !== "function") throw new TypeError("expected a JavaScript function");
    return stringify(await fn() ?? null);
})
