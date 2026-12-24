package speech

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/liria24/voicett/internal/pagecache"
)

var (
	naistJdicEvictMu   sync.Mutex
	openJTalkDictFiles = []string{"sys.dic", "matrix.bin", "char.bin", "unk.dic"}
)

// EvictFilePageCache advises Linux to drop clean page-cache pages for path.
// On non-Linux platforms it is a no-op.
func EvictFilePageCache(path string, syncFirst bool) {
	pagecache.EvictFile(path, syncFirst)
}

// EvictDirPageCache walks dir recursively and evicts page cache for regular non-hidden
// files whose extension matches exts (case-insensitive; empty exts matches all files).
func EvictDirPageCache(dir string, exts []string, syncFirst bool) {
	pagecache.EvictDir(dir, exts, syncFirst)
}

// EvictGlobPageCache expands glob patterns (e.g. /usr/local/lib/libvoicevox_onnxruntime.so*)
// and evicts clean page cache for all matching regular files.
func EvictGlobPageCache(patterns ...string) {
	pagecache.EvictGlob(patterns...)
}

func evictOpenJTalkDictIfPeerStopped(dicDir string, peerState func() SupervisorState) {
	dicDir = strings.TrimSpace(dicDir)
	if dicDir == "" {
		return
	}
	naistJdicEvictMu.Lock()
	defer naistJdicEvictMu.Unlock()
	if peerState != nil && peerState() != StateStopped {
		return
	}
	for _, name := range openJTalkDictFiles {
		pagecache.EvictFile(filepath.Join(dicDir, name), false)
	}
}
