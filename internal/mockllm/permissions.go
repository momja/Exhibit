package mockllm

import "strings"

// A single turn can save new source and then ask for the access it needs.
func permissionEditDemo(userText, lastTool string) (turnPlan, bool) {
	if strings.TrimSpace(userText) != "Add a button to copy the shopping list." {
		return turnPlan{}, false
	}
	switch lastTool {
	case "get_artifact":
		const button = `<button id="copy">Copy list</button><script>
			const button = document.getElementById('copy');
			button.onclick = async () => {
				await navigator.clipboard.writeText(document.querySelector('li').textContent);
				button.textContent = 'Copied';
			};
		</script>`
		edits := []map[string]string{{"oldText": "<!-- copy -->", "newText": button}}
		return turnPlan{kind: "tool", toolName: "edit_artifact", toolArgs: map[string]any{"edits": edits}}, true
	case "edit_artifact":
		return turnPlan{kind: "tool", toolName: "request_permission", toolArgs: permissionDemo("Let me copy the shopping list.")}, true
	}
	return turnPlan{}, false
}

// Exercise the real inspection and owner interaction tools in a predictable
// order, even when a prepared source read precedes the first model request.
func permissionDemo(userText string) map[string]any {
	switch strings.TrimSpace(userText) {
	case "Let me copy the shopping list.":
		return map[string]any{"permission": "clipboard", "reason": "Copy the ingredients so you can paste them into your shopping list."}
	case "Use the camera to scan a recipe.":
		return map[string]any{"permission": "camera", "reason": "Take a picture of a printed recipe to add it to your collection."}
	case "Look up recipes by ingredient.":
		return map[string]any{"permission": "site", "origin": "https://recipes.example.com", "reason": "Send ingredient names to the recipe service and show matching recipes."}
	case "Let me download my recipes.":
		return map[string]any{"permission": "downloads", "reason": "Save a copy of your recipes on this device."}
	case "Review sharing for my recipes.":
		return map[string]any{"permission": "sharing", "reason": "Choose who can see your recipes and whether they can change the same list."}
	case "Review my recipe accounts.":
		return map[string]any{"permission": "connections", "reason": "Choose an account for importing saved recipes."}
	case "Keep my recipe list up to date.":
		return map[string]any{"permission": "schedules", "reason": "Review when Jigsmith refreshes the recipe list."}
	case "Review how I can log runs.":
		return map[string]any{"permission": "actions", "reason": "Choose who can add entries to your run log."}
	case "Suggest substitutions with AI.":
		return map[string]any{"permission": "ai", "reason": "Send ingredients to the AI service to suggest substitutions."}
	case "Use server requests for recipe search.":
		return map[string]any{"permission": "relay", "reason": "Send searches to the recipe service through Jigsmith."}
	}
	return nil
}
