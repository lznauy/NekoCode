package graph

import (
	"path/filepath"
)

var extToLang = map[string]string{
	".go":   "go",
	".js":   "javascript",
	".jsx":  "javascript",
	".mjs":  "javascript",
	".cjs":  "javascript",
	".ts":   "typescript",
	".tsx":  "typescript",
	".mts":  "typescript",
	".cts":  "typescript",
	".py":   "python",
	".rs":   "rust",
	".java": "java",
}

// LanguageForFile returns the language name for a file extension, or "unknown".
func LanguageForFile(ext string) string {
	if lang, ok := extToLang[ext]; ok {
		return lang
	}
	return "unknown"
}

func detectLanguage(g *Graph) string {
	langs := make(map[string]int)
	for _, n := range g.Nodes {
		ext := filepath.Ext(n.File)
		if lang := LanguageForFile(ext); lang != "unknown" {
			langs[lang]++
		}
	}
	maxCount := 0
	lang := "unknown"
	for l, c := range langs {
		if c > maxCount || c == maxCount && l < lang {
			maxCount = c
			lang = l
		}
	}
	return lang
}
