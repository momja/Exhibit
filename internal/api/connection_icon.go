package api

import "strings"

// Only reviewed filenames reach the asset helper. Use the configured toolkit
// slug when a vendor account's provider ID is a local alias.
func connectionIconAsset(provider string) string {
	id := strings.TrimPrefix(strings.ToLower(provider), "vendor:")
	// Toolkit IDs and operator-configured IDs use both separators.
	id = strings.ReplaceAll(id, "-", "_")
	if mark := connectionMarks[id]; mark != "" {
		return "connections/" + mark + ".svg"
	}
	return ""
}

var connectionMarks = map[string]string{
	"airtable":   "airtable",
	"asana":      "asana-icon",
	"bitbucket":  "bitbucket",
	"box":        "box",
	"calendly":   "calendly",
	"clickup":    "clickup",
	"confluence": "confluence",
	"discord":    "discord-icon",
	"discordbot": "discord-icon",
	"dropbox":    "dropbox",
	"facebook":   "facebook",
	"figma":      "figma",
	"github":     "github-icon",
	"gitlab":     "gitlab-icon",
	"hubspot":    "hubspot",
	"instagram":  "instagram-icon",
	"jira":       "jira",
	"linear":     "linear-icon",
	"linkedin":   "linkedin-icon",
	"notion":     "notion-icon",
	"reddit":     "reddit-icon",
	"salesforce": "salesforce",
	"shopify":    "shopify",
	"slack":      "slack-icon",
	"slackbot":   "slack-icon",
	"spotify":    "spotify-icon",
	"strava":     "strava",
	"stripe":     "stripe",
	"telegram":   "telegram",
	"todoist":    "todoist",
	"trello":     "trello",
	"twitter":    "x",
	"whatsapp":   "whatsapp-icon",
	"x":          "x",
	"youtube":    "youtube-icon",
	"zendesk":    "zendesk-icon",
	"zoom":       "zoom-icon",

	"google":               "google-icon",
	"gmail":                "google-gmail-2020",
	"googleads":            "google-ads",
	"google_ads":           "google-ads",
	"google_analytics":     "google-analytics",
	"googleanalytics":      "google-analytics",
	"googlecalendar":       "google-calendar-2020",
	"google_calendar":      "google-calendar-2020",
	"google_chat":          "googlechat",
	"googlechat":           "googlechat",
	"google_cloud":         "google-cloud",
	"google_cloud_console": "google-cloud",
	"googledocs":           "googledocs",
	"google_docs":          "googledocs",
	"googledrive":          "google-drive-2020",
	"google_drive":         "google-drive-2020",
	"googleforms":          "googleforms",
	"google_forms":         "googleforms",
	"googlekeep":           "google-keep-2020",
	"google_keep":          "google-keep-2020",
	"google_maps":          "google-maps",
	"googlemaps":           "google-maps",
	"googlemeet":           "google-meet-2020",
	"google_meet":          "google-meet-2020",
	"googlephotos":         "google-photos-2020",
	"google_photos":        "google-photos-2020",
	"googlesheets":         "googlesheets",
	"google_sheets":        "googlesheets",
	"googleslides":         "googleslides",
	"google_slides":        "googleslides",
	"googletasks":          "googletasks",
	"google_tasks":         "googletasks",

	"microsoft":          "microsoft-icon",
	"microsoft_365":      "microsoft-icon",
	"microsoft365":       "microsoft-icon",
	"microsoft_onedrive": "microsoft-onedrive",
	"microsoft_teams":    "microsoft-teams",
	"microsoftteams":     "microsoft-teams",
	"teams":              "microsoft-teams",
	"onedrive":           "microsoft-onedrive",
	"one_drive":          "microsoft-onedrive",
	"outlook":            "microsoftoutlook",
	"microsoft_outlook":  "microsoftoutlook",
	"microsoftoutlook":   "microsoftoutlook",
}
