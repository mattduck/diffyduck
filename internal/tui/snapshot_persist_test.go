package tui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattduck/diffyduck/pkg/content"
	"github.com/mattduck/diffyduck/pkg/git"
	"github.com/mattduck/diffyduck/pkg/sidebyside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newSnapshotPersistModel(mock *git.MockGit, snapshots []string) Model {
	commit := sidebyside.CommitSet{Info: sidebyside.CommitInfo{Subject: "diff"}}
	opts := []Option{WithAutoSnapshots(true), WithBaseSHA("base"), WithBranch("main"), WithGit(mock)}
	if len(snapshots) > 0 {
		opts = append(opts, WithPersistedSnapshots(snapshots))
	}
	return NewWithCommits([]sidebyside.CommitSet{commit}, opts...)
}

// The first snapshot expects no ref; a later one expects the ref to hold
// the snapshot it was taken on top of.
func TestCreateSnapshot_CarriesExpectedRef(t *testing.T) {
	m := newSnapshotPersistModel(&git.MockGit{}, nil)
	msg := m.createSnapshot()().(SnapshotCreatedMsg)
	assert.Equal(t, "", msg.PrevRef)

	m = newSnapshotPersistModel(&git.MockGit{}, []string{"s1", "s2"})
	msg = m.createSnapshot()().(SnapshotCreatedMsg)
	assert.Equal(t, "s2", msg.PrevRef)
}

func TestHandleSnapshot_CarriesExpectedRef(t *testing.T) {
	m := newSnapshotPersistModel(&git.MockGit{}, []string{"s1"})
	m.showSnapshots = true
	cmd := m.handleSnapshot()
	require.NotNil(t, cmd)
	msg := cmd().(SnapshotDiffReadyMsg)
	require.NoError(t, msg.Err)
	assert.Equal(t, "s1", msg.PrevRef)
}

func TestSnapshotMsgs_PersistWithExpectedRef(t *testing.T) {
	mock := &git.MockGit{}
	m := newSnapshotPersistModel(mock, nil)
	nm, _ := m.Update(SnapshotCreatedMsg{SHA: "s1", Branch: "main", BaseSHA: "base"})
	m = nm.(Model)
	nm, _ = m.Update(SnapshotDiffReadyMsg{SnapshotSHA: "s2", PrevRef: "s1", Branch: "main", BaseSHA: "base"})
	m = nm.(Model)

	assert.Equal(t, []git.SnapshotRefUpdate{
		{Branch: "main", BaseSHA: "base", SHA: "s1", OldSHA: ""},
		{Branch: "main", BaseSHA: "base", SHA: "s2", OldSHA: "s1"},
	}, mock.SnapshotRefUpdates)
	assert.Equal(t, []string{"s1", "s2"}, m.snapshots)
}

// A ref moved by another session is reported, not silently overwritten or
// silently dropped; the snapshot stays in memory.
func TestSnapshotMsgs_ReportRefMovedByAnotherSession(t *testing.T) {
	for name, msg := range map[string]any{
		"created": SnapshotCreatedMsg{SHA: "s2", PrevRef: "s1", Branch: "main", BaseSHA: "base"},
		"diff":    SnapshotDiffReadyMsg{SnapshotSHA: "s2", PrevRef: "s1", Branch: "main", BaseSHA: "base"},
		"silent":  SnapshotCreatedSilentMsg{SHA: "s2", PrevRef: "s1"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &git.MockGit{UpdateSnapshotRefErr: fmt.Errorf("%w: x", git.ErrSnapshotRefMoved)}
			m := newSnapshotPersistModel(mock, []string{"s1"})
			nm, _ := m.Update(msg)
			m = nm.(Model)
			assert.Contains(t, m.statusMessage, "another dfd session")
			assert.Equal(t, m.statusMessage, m.statusError)
			assert.Equal(t, []string{"s1", "s2"}, m.snapshots)
		})
	}
}

// concurrencyGit counts how many file reads run at once.
type concurrencyGit struct {
	*git.MockGit
	mu       sync.Mutex
	inFlight int
	max      int
	calls    atomic.Int64
}

func (g *concurrencyGit) GetFileContentReader(ref, path string) (io.ReadCloser, func(bool) error, error) {
	g.calls.Add(1)
	g.mu.Lock()
	g.inFlight++
	g.max = max(g.max, g.inFlight)
	g.mu.Unlock()
	time.Sleep(time.Millisecond)
	g.mu.Lock()
	g.inFlight--
	g.mu.Unlock()
	return io.NopCloser(strings.NewReader("x\n")), func(bool) error { return nil }, nil
}

// A large snapshot must not start a git process per file all at once.
func TestFetchSnapshotFilesContent_BoundsConcurrency(t *testing.T) {
	g := &concurrencyGit{MockGit: &git.MockGit{}}
	files := make([]sidebyside.FilePair, 200)
	for i := range files {
		p := fmt.Sprintf("f%d.go", i)
		files[i] = sidebyside.FilePair{OldPath: "a/" + p, NewPath: "b/" + p}
	}
	m := New(files)
	m.git = g

	cmd := m.FetchSnapshotFilesContent("old", "new", 0, len(files))
	require.NotNil(t, cmd)
	msg := cmd().(AllContentLoadedMsg)
	require.Len(t, msg.Contents, len(files))
	assert.Equal(t, int64(2*len(files)), g.calls.Load())
	assert.LessOrEqual(t, g.max, maxContentFetches)

	// The same bound applies to a whole-diff load.
	g2 := &concurrencyGit{MockGit: &git.MockGit{}}
	m2 := New(files)
	m2.fetcher = content.NewFetcher(g2, content.ModeDiffRefs, "old", "new")
	msg = m2.FetchAllFileContent()().(AllContentLoadedMsg)
	require.Len(t, msg.Contents, len(files))
	assert.LessOrEqual(t, g2.max, maxContentFetches)
}

// A ref moved by this session itself (the startup snapshot and S both chose
// the same parent), or deleted by startup expiry, is written anyway; a ref
// holding a snapshot this session never took is not.
func TestPersistSnapshot_RetriesWhenRefMovedWithoutAnotherSession(t *testing.T) {
	moved := fmt.Errorf("%w: x", git.ErrSnapshotRefMoved)
	for name, tc := range map[string]struct {
		tip      string
		wantSave bool
	}{
		"own sibling":   {tip: "sib", wantSave: true},
		"ref deleted":   {tip: "", wantSave: true},
		"other session": {tip: "foreign", wantSave: false},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &git.MockGit{UpdateSnapshotRefErrs: []error{moved}, SnapshotRefTipVal: tc.tip}
			m := newSnapshotPersistModel(mock, []string{"p", "sib"})
			nm, _ := m.Update(SnapshotCreatedSilentMsg{SHA: "s2", PrevRef: "p"})
			m = nm.(Model)
			if tc.wantSave {
				require.Len(t, mock.SnapshotRefUpdates, 2)
				assert.Equal(t, tc.tip, mock.SnapshotRefUpdates[1].OldSHA)
				assert.Empty(t, m.statusError)
			} else {
				assert.Len(t, mock.SnapshotRefUpdates, 1)
				assert.Contains(t, m.statusError, "another dfd session")
			}
		})
	}
}
