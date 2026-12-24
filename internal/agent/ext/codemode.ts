/**
 * codemode without the model bridge (Exh-9sy8).
 *
 * Pi's own `codemode` extension (`-e builtin:codemode`) registers the same tool
 * with its `models` global: from a script, `models.classify()` and
 * `models.generateImages()` make provider requests with the session's key. Those
 * requests are metered, but nothing can bound *which* models a script reaches —
 * the bridge is credential-scoped, not model-scoped, and no setting or hook
 * narrows it: Pi's `codemode` settings are `mode` and `inlineBudget`, and a
 * script can reach the object by any expression (`globalThis['mod' + 'els']`),
 * so blocking on script text would not be enforcement.
 *
 * Jigsmith needs the computation and not the provider calls, so this file
 * registers the same tool through the factory Pi exports for SDK hosts, with
 * `models: false`: the catalog, classifiers and image generation are not
 * reachable from a sandbox at all. Everything else is Pi's tool unchanged, and
 * the sandbox still has no filesystem, network, or timers.
 *
 * Loaded by the service as `-e codemode.ts` next to the jigsmith extension, in
 * place of `builtin:codemode`. See `agent.md`.
 */
import { createCodemodeExtension } from "@earendil-works/pi-coding-agent";

export default createCodemodeExtension({ models: false });
