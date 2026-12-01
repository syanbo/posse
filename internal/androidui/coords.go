package androidui

import (
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"sync/atomic"
)

// PhysicalToVideo 将 UI 树物理坐标缩放到 scrcpy 视频流坐标系，并在方向反转时拒绝旧坐标。
func PhysicalToVideo(pt, physical, video image.Point) (image.Point, error) {
	if physical.X <= 0 || physical.Y <= 0 || video.X <= 0 || video.Y <= 0 {
		return image.Point{}, errors.New("invalid Android screen or video dimensions")
	}
	if pt.X < 0 || pt.Y < 0 || pt.X >= physical.X || pt.Y >= physical.Y {
		return image.Point{}, fmt.Errorf("coordinates (%d,%d) out of screen bounds %dx%d", pt.X, pt.Y, physical.X, physical.Y)
	}
	if physical.X != physical.Y && video.X != video.Y && (physical.X > physical.Y) != (video.X > video.Y) {
		return image.Point{}, errors.New("Android screen orientation changed; run observe again")
	}
	if physical == video {
		return pt, nil
	}
	vx := int(math.Round(float64(pt.X) * float64(video.X) / float64(physical.X)))
	vy := int(math.Round(float64(pt.Y) * float64(video.Y) / float64(physical.Y)))
	vx = max(0, min(vx, video.X-1))
	vy = max(0, min(vy, video.Y-1))
	return image.Pt(vx, vy), nil
}

// SnapshotStore 保存当前设备流最近一次观察的短编号映射，强绑定画面代次 generation。
type SnapshotStore struct {
	seq atomic.Uint64

	mu           sync.RWMutex
	snapshotID   string
	generation   uint64
	physicalSize image.Point
	refs         map[string]Node
	last         *Observation
}

func (s *SnapshotStore) Save(obs *Observation, generation uint64) string {
	id := fmt.Sprintf("s%d", s.seq.Add(1))
	obs.SnapshotID = id
	obs.Generation = generation
	refs := make(map[string]Node, len(obs.Nodes))
	for _, n := range obs.Nodes {
		if n.Ref != "" {
			refs[n.Ref] = n
		}
	}
	s.mu.Lock()
	s.snapshotID = id
	s.generation = generation
	s.physicalSize = image.Pt(obs.Width, obs.Height)
	s.refs = refs
	s.last = obs
	s.mu.Unlock()
	return id
}

func (s *SnapshotStore) Clear() {
	s.mu.Lock()
	s.snapshotID = ""
	s.generation = 0
	s.physicalSize = image.Point{}
	s.refs = nil
	s.last = nil
	s.mu.Unlock()
}

func (s *SnapshotStore) Last(expectedGen uint64) *Observation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.last == nil || (expectedGen != 0 && s.generation != expectedGen) {
		return nil
	}
	return s.last
}

func (s *SnapshotStore) PhysicalSize(expectedGen uint64) (image.Point, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.physicalSize.X <= 0 || s.physicalSize.Y <= 0 {
		return image.Point{}, false
	}
	if expectedGen != 0 && s.generation != expectedGen {
		return image.Point{}, false
	}
	return s.physicalSize, true
}

func (s *SnapshotStore) ResolveRef(ref string, expectedGen uint64) (Node, image.Point, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshotID == "" || len(s.refs) == 0 {
		return Node{}, image.Point{}, errors.New("no Android observation snapshot; run observe first")
	}
	if expectedGen != 0 && s.generation != expectedGen {
		return Node{}, image.Point{}, errors.New("Android screen changed since last observe; run observe again")
	}
	n, ok := s.refs[ref]
	if !ok {
		return Node{}, image.Point{}, fmt.Errorf("unknown Android element ref %q in snapshot %s", ref, s.snapshotID)
	}
	return n, s.physicalSize, nil
}
