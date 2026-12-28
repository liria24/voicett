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
