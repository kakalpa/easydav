package davserver

import (
	"mime"
	"path/filepath"
	"strings"
)

// mediaMimeTypes guarantees accurate Content-Type headers for video, audio, and subtitle formats
// across all OSes (Windows, macOS, minimal Linux) so Smart TVs and players like MX Player, VLC,
// Kodi, and ExoPlayer stream reliably instead of receiving application/octet-stream or wrong types.
var mediaMimeTypes = map[string]string{
	// Video containers
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mkv":  "video/x-matroska",
	".webm": "video/webm",
	".avi":  "video/x-msvideo",
	".mov":  "video/quicktime",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".mts":  "video/mp2t",
	".flv":  "video/x-flv",
	".wmv":  "video/x-ms-wmv",
	".asf":  "video/x-ms-asf",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".vob":  "video/mpeg",
	".3gp":  "video/3gpp",
	".3g2":  "video/3gpp2",
	".ogv":  "video/ogg",
	".rmvb": "application/vnd.rn-realmedia-vbr",
	".divx": "video/divx",
	".f4v":  "video/x-f4v",

	// Audio formats
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".aac":  "audio/aac",
	".flac": "audio/flac",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".oga":  "audio/ogg",
	".opus": "audio/opus",
	".wma":  "audio/x-ms-wma",
	".ac3":  "audio/ac3",
	".dts":  "audio/vnd.dts",

	// Subtitles (frequently requested alongside videos by MX Player / Kodi / Nova)
	".srt": "application/x-subrip",
	".vtt": "text/vtt; charset=utf-8",
	".ass": "text/x-ssa; charset=utf-8",
	".ssa": "text/x-ssa; charset=utf-8",
	".sub": "text/plain; charset=utf-8",
	".idx": "application/octet-stream",
}

func init() {
	for ext, mt := range mediaMimeTypes {
		_ = mime.AddExtensionType(ext, mt)
	}
}

// MediaContentType returns the preferred MIME type for a filename, prioritizing our explicit
// media/subtitle map (fixing OS bugs like .ts -> Qt Linguist or missing .mkv on Windows/Alpine).
func MediaContentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if mt, ok := mediaMimeTypes[ext]; ok {
		return mt
	}
	return mime.TypeByExtension(ext)
}
