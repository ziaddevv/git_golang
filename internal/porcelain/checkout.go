package porcelain

import (
	"fmt"
	"sort"
	"strings"

	"mygit/internal/index"
	"mygit/internal/object"
	"mygit/internal/repo"
	"mygit/internal/utils"
	"mygit/internal/worktree"
)

func Checkout(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: mygit checkout <branch>")
	}
	branchName := args[0]

	// 1. target branch must exist and have a commit
	branches, err := repo.ListBranches()
	if err != nil {
		return err
	}
	found := false
	for _, b := range branches {
		if b == branchName {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("error: branch '%s' not found", branchName)
	}

	_, targetHash, err := repo.ResolveRef(utils.Join("refs/heads", branchName))
	if err != nil {
		return err
	}
	if targetHash == "" {
		return fmt.Errorf("error: branch '%s' has no commit", branchName)
	}

	// 2. current HEAD (may be empty for fresh repos)
	currentRef, headHash, err := repo.ResolveRef("HEAD")
	if err != nil {
		return err
	}

	// already on this branch? ResolveRef returns the final ref like "refs/heads/main"
	if strings.TrimPrefix(currentRef, "refs/heads/") == branchName {
		fmt.Printf("Already on '%s'\n", branchName)
		return nil
	}

	// 3. build the four snapshots
	headMap, err := loadCommitSnapshot(headHash)
	if err != nil {
		return err
	}
	targetMap, err := loadCommitSnapshot(targetHash)
	if err != nil {
		return err
	}

	workDirEntries, err := worktree.ReadWorkTree()
	if err != nil {
		return err
	}
	workDirMap := ParseWorkTree(workDirEntries)

	idx, err := index.ReadIndex()
	if err != nil {
		return err
	}
	indexMap := ParseIndex(idx)

	// 4. safety check — abort before touching anything if there are conflicts
	conflicts := canCheckout(headMap, targetMap, workDirMap, indexMap)
	if len(conflicts) > 0 {
		msg := "error: checkout would overwrite local changes in:\n"
		for _, p := range conflicts {
			msg += "\t" + p + "\n"
		}
		msg += "Please commit or stash your changes before switching branches.\nAborting"
		return fmt.Errorf("%s", msg)
	}

	// 5. update working directory and index
	if err := applyCheckout(headMap, targetMap, indexMap, idx); err != nil {
		return err
	}

	// 6. move HEAD last — only after everything else succeeded
	headContent := []byte("ref: refs/heads/" + branchName + "\n")
	if err := utils.WriteFileSafely(utils.HeadPath(), headContent); err != nil {
		return err
	}

	fmt.Printf("Switched to branch '%s'\n", branchName)
	return nil
}

func CreateAndCheckoutBranch(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: mygit checkout -b <branch>")
	}
	branchName := args[0]

	if err := CreateBranch(branchName); err != nil {
		return err
	}
	return Checkout([]string{branchName})
}

// loadCommitSnapshot returns path -> blob hash for a commit.
// An empty hash (no commits yet) gives an empty snapshot.
func loadCommitSnapshot(commitHash string) (Snapshot, error) {
	snap := make(Snapshot)
	if commitHash == "" {
		return snap, nil
	}
	commit, err := object.GetCommitbyHash(commitHash)
	if err != nil {
		return nil, err
	}
	entries, err := object.ReadTreeEntries(commit.TreeHash)
	if err != nil {
		return nil, err
	}
	if err := ParseTreeObject(entries, "", snap); err != nil {
		return nil, err
	}
	return snap, nil
}

// canCheckout returns the sorted list of paths that block the checkout.
// An empty list means the checkout is safe.
func canCheckout(headMap, targetMap, workDirMap, indexMap Snapshot) []string {

	paths := make(map[string]struct{})
	for _, m := range []Snapshot{headMap, targetMap, workDirMap, indexMap} {
		for p := range m {
			paths[p] = struct{}{}
		}
	}

	conflictSet := make(map[string]struct{})

	for p := range paths {
		H, hOK := headMap[p]
		T, tOK := targetMap[p]
		I, iOK := indexMap[p]
		W, wOK := workDirMap[p]

		// HEAD == TARGET for this path: nothing to change, local state carries over
		if hOK == tOK && H == T {
			continue
		}

		// Rule A: index already matches target — do not touch the work file
		if iOK == tOK && I == T {
			continue
		}

		// Rule B: index is clean against HEAD
		if iOK == hOK && I == H {
			if hOK {
				// tracked in HEAD: work file must be unmodified
				if wOK && W != H {
					conflictSet[p] = struct{}{}
				}
			} else if wOK {
				// untracked file would be overwritten by the target
				conflictSet[p] = struct{}{}
			}
			continue
		}

		// Rule C: staged change (add, modify, delete) — always a conflict
		conflictSet[p] = struct{}{}
	}

	// file/directory conflicts
	// target has a/b/c.txt, but "a" or "a/b" is a regular file locally
	for p := range targetMap {
		for _, q := range parentPaths(p) {
			_, inWork := workDirMap[q]
			_, inIndex := indexMap[q]
			if inWork || inIndex {
				if _, inHead := headMap[q]; !inHead {
					conflictSet[q] = struct{}{}
				}
			}
		}
	}

	// target has a file "a", but locally "a/" is a directory with extra files
	for _, m := range []Snapshot{workDirMap, indexMap} {
		for s := range m {
			for _, q := range parentPaths(s) {
				if _, targetHasFile := targetMap[q]; targetHasFile {
					if _, inHead := headMap[s]; !inHead {
						conflictSet[s] = struct{}{}
					}
				}
			}
		}
	}

	conflicts := make([]string, 0, len(conflictSet))
	for p := range conflictSet {
		conflicts = append(conflicts, p)
	}
	sort.Strings(conflicts)
	return conflicts
}

func applyCheckout(headMap, targetMap, indexMap Snapshot, idx *index.Index) error {
	paths := make(map[string]struct{})
	for _, m := range []Snapshot{headMap, targetMap} {
		for p := range m {
			paths[p] = struct{}{}
		}
	}

	var toDelete, toWrite []string

	for p := range paths {
		H, hOK := headMap[p]
		T, tOK := targetMap[p]
		I, iOK := indexMap[p]

		// same in both branches — leave everything alone
		if hOK == tOK && H == T {
			continue
		}
		// index already matches target — do not touch work file
		if iOK == tOK && I == T {
			continue
		}

		if tOK {
			toWrite = append(toWrite, p)
		} else {
			toDelete = append(toDelete, p)
		}
	}

	// deletions first so a file can be replaced by a directory of the same name
	for _, p := range toDelete {
		fp := utils.FromSlash(p)
		if err := utils.RemoveFile(fp); err != nil && !utils.IsNotExist(err) {
			return err
		}
		idx.Remove(p)
		removeEmptyParents(fp)
	}

	// then writes
	for _, p := range toWrite {
		fp := utils.FromSlash(p)
		hash := targetMap[p]

		// read blob content from the object store
		data, err := object.Content(hash)
		if err != nil {
			return fmt.Errorf("failed to read blob %s for %s: %w", hash, p, err)
		}

		if err := utils.WriteFileSafely(fp, data); err != nil {
			return err
		}

		// create an index entry from the freshly written file
		entry, err := index.NewEntryFromFile(p, hash)
		if err != nil {
			return fmt.Errorf("failed to create index entry for %s: %w", p, err)
		}
		idx.Add(entry)
	}

	return index.Save(idx)
}

// removeEmptyParents deletes empty parent directories left behind by file removal.
// os.Remove fails on non-empty dirs, which naturally stops the loop.
func removeEmptyParents(fp string) {
	dir := utils.Dir(fp)
	for dir != "." && dir != utils.Separator() {
		if err := utils.RemoveFile(dir); err != nil {
			return
		}
		dir = utils.Dir(dir)
	}
}

// parentPaths returns all parent directory prefixes of a slash-separated path.
// "a/b/c.txt" -> ["a", "a/b"]
func parentPaths(p string) []string {
	var out []string
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			out = append(out, p[:i])
		}
	}
	return out
}
