package api

import "github.com/momja/Jigsmith/internal/messages"

// Spaces describe provenance, independently of the current search or filters.
// Destinations stay available even when their current count is zero.
type gallerySpace struct {
	Path      string
	Label     string
	Icon      string
	Count     int
	ShowCount bool
	Active    bool
}

func newGallerySpaces(activePath string, sharedWith, sharedBy int) []gallerySpace {
	spaces := []gallerySpace{
		{Path: "/", Label: messages.Text(messages.EnglishUS, "server.api.galleryspaces.starred"), Icon: "ph-star"},
		{Path: "/search", Label: messages.Text(messages.EnglishUS, "server.api.galleryspaces.search"), Icon: "ph-magnifying-glass"},
		{Path: "/shared", Label: messages.Text(messages.EnglishUS, "server.api.galleryspaces.shared"), Icon: "ph-share-network", Count: sharedWith + sharedBy, ShowCount: true},
		{Path: "/activity", Label: messages.Text(messages.EnglishUS, "server.api.galleryspaces.activity"), Icon: "ph-clock-counter-clockwise"},
	}
	for i := range spaces {
		spaces[i].Active = spaces[i].Path == activePath
	}
	return spaces
}
