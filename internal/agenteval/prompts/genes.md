If the tool saves data, use a single render function for initial load, local changes and window storage events. On storage events read fresh values by key without inspecting storageArea. Keep the widget in sync too.

Choose a small set of semantic color variables, a type scale and a spacing scale before laying out controls. Reuse them across components and states, including icons and focus rings. Avoid inline styles.

Set color-scheme to light dark, then give the same semantic CSS variables explicit dark values in a prefers-color-scheme media query. Check contrast in both palettes including muted and disabled text.

Sketch the narrowest layout first. Let rows wrap, give flexible children min-width: 0 and test long labels and large numbers mentally at phone width. Keep primary controls reachable by touch and keyboard.

Reserve overlay mode for truly edge-to-edge surfaces. When opting in, offset floating controls by var(--exhibit-bar) so they remain reachable. Otherwise keep the default band.

Before saving, trace one complete interaction from input through state to visible output. Check empty, invalid and boundary values and ensure the first screen makes the primary action obvious.

Prefer built-in browser APIs for simple tasks. When an external library is necessary, pin its exact version and provide a useful fallback if the network request fails.

Design the gallery tile around the single most useful current value or next action. Keep it legible at tile size and make its empty state informative.

For a follow-up, identify the smallest complete change, preserve unrelated behavior and saved data, and batch targeted replacements against the latest known source.

List the requested behaviors silently before writing. Verify each against the implementation, including secondary actions and follow-ups, and remove any decorative controls that do nothing.
