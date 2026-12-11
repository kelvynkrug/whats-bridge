package whatsapp

import "github.com/kelvynkrug/whats-bridge/internal/store"

// removeMediaFiles is the default of Deps.RemoveMediaFiles: the same removal retention
// uses, so a revoke finds the files where the media processor wrote them.
var removeMediaFiles = store.RemoveMediaFiles
