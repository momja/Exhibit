// Minimal TypeBox test double for jigsmith.test.ts (see package.json above).
// Implements just the builders jigsmith.ts uses; every schema is an opaque
// descriptor object. Never used outside tests — pi resolves the real
// `typebox` package when it loads the extension.
function desc(kind, props) {
	return { kind, ...(props || {}) };
}

export const Type = {
 Literal(value) { return desc("literal", { const: value }); },
 Union(schemas) { return desc("union", { anyOf: schemas }); },
	Object(props, opts) {
		return desc("object", { properties: props || {}, ...(opts || {}) });
	},
	Array(items, opts) {
		return desc("array", { items, ...(opts || {}) });
	},
	Integer(opts) { return desc("integer", opts); },
	String(opts) {
		return desc("string", opts);
	},
	Boolean(opts) {
		return desc("boolean", opts);
	},
	Optional(schema) {
		return { ...schema, optional: true };
	},
};
