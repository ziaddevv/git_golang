# mygit

A Git implementation written from scratch in Go.

This project rebuilds Git from the ground up—from low-level object storage and the binary staging index all the way up to high-level porcelain commands like `diff`, `status`, `log`, `branch`, and safe `checkout`. Repository data lives in `.mygit/` using Git's real on-disk formats.

---

## Commands Built

### Plumbing (Low-Level)

| Command | What it does |
| --- | --- |
| `hash-object [-w] [--stdin] [-t <type>] <file>` | Computes an object's SHA-1 hash and optionally compresses & writes it to `.mygit/objects` |
| `cat-file [-t \| -s \| -p] <hash>` | Reads and decompresses an object to inspect its type, size, or pretty-printed contents |
| `update-index --add \| --remove \| --cacheinfo` | Directly adds, updates, or removes file entries in the binary `.mygit/index` |
| `write-tree` | Builds hierarchical tree objects from the flat staging index and returns the root tree hash |
| `commit-tree <tree> -m <msg> [-p <parent>]...` | Creates a commit object pointing to a tree and zero or more parent commits |
| `update-ref [-d] <ref> [<commit-hash>]` | Safely creates, updates, or deletes a reference after validating the target commit |

### Porcelain (High-Level)

| Command | What it does |
| --- | --- |
| `init [dir]` | Initializes the `.mygit/` directory layout (`objects`, `refs`, `HEAD`, `config`) |
| `add <path>...` | Recursively walks files/directories, hashes blobs, and updates the staging index |
| `status` | Compares `HEAD`, index, and working tree to report staged, unstaged, and untracked files |
| `diff [--staged]` | Computes line-by-line diffs (`index ↔ worktree`, or `HEAD ↔ index` with `--staged`) with colored unified hunks |
| `commit -m <msg>` | Pipelines `write-tree` → `commit-tree` → `update-ref` on the current branch |
| `log` | Walks the commit history from `HEAD` and prints formatted commit metadata |
| `branch [name \| -v \| -m \| -d \| -D]` | Lists, creates, renames, or deletes branches (with active-branch protection) |
| `checkout [-b] <branch>` | Safely switches branches (or creates and switches) with pre-flight conflict detection |

---

## Algorithms & Internals

### 1. Content-Addressed Object Store
Every `blob`, `tree`, and `commit` is serialized using Git's exact header format:

```text
<type> <size>\0<content>
```

The raw bytes are hashed with **SHA-1** and compressed with **zlib**, then stored under `.mygit/objects/<first-2-hex>/<remaining-38-hex>`. Because object IDs are derived from content, identical files and subtrees are automatically deduplicated.

### 2. Binary `DIRC` v2 Index (Staging Area)
Instead of a custom text file, `.mygit/index` implements Git's binary **DIRC v2** format:
- **12-byte big-endian header**: magic signature (`DIRC`), version (`2`), and entry count.
- **Packed entries**: filesystem stat metadata (`ctime`, `mtime`, `dev`, `ino`, `mode`, `uid`, `gid`, `size`), 20-byte raw SHA-1, flags, and NUL-terminated path padded to 8-byte boundaries.
- **Integrity footer**: trailing 20-byte SHA-1 checksum over the entire index buffer.

### 3. Trie-Based Recursive Tree Builder (`write-tree`)
The index stores files as a flat list of paths (`a/b/file.txt`), while Git trees are nested directories. `write-tree` bridges the two using a **prefix trie**:
1. Inserts every staged file path into a `Trie`, rejecting invalid segments or file/directory path collisions.
2. Runs a **post-order DFS** bottom-up over the trie:
   - Sorts each directory's entries using Git's tree sort rule (subdirectories with mode `40000` are compared with a trailing `/`).
   - Serializes entries as `<mode> <name>\0<20-byte-sha1>` and writes each subtree object to `.mygit/objects`.
   - Bubbles each subtree's SHA-1 up to its parent until the root tree hash is produced.

### 4. Myers Diff & Unified Hunk Generation (`diff`)
File differences are computed from scratch using **Eugene Myers' Shortest Edit Script (SES)** algorithm:
- **Forward pass**: explores edit distances `d = 0..N+M` across diagonals `k = x - y`, greedily sliding down diagonal "snakes" of matching lines and saving snapshots of the frontier (`v`) at every step.
- **Backtracking**: walks backwards through the saved traces to reconstruct the minimal sequence of `Equal`, `Insert`, and `Delete` operations.
- **Hunk grouping**: wraps each edit in 3 lines of surrounding context, merges overlapping or adjacent windows into unified hunks (`@@ -oldStart,oldCount +newStart,newCount @@`), handles deleted files (`+++ /dev/null`), and renders ANSI-colored output.

### 5. Safe Branch Checkout via 4-Way Snapshot Analysis (`checkout`)
Switching branches never mutates disk until it proves the transition is safe. `checkout` builds four path-to-blob-hash maps—**`HEAD`**, **target branch**, **index**, and **working tree**—and validates every path up front:
- Files unchanged between `HEAD` and target keep their local edits untouched.
- Aborts before modifying anything if a checkout would overwrite modified tracked files, clobber untracked files, clash with staged changes, or hit a **file/directory collision** (e.g., a local file `a` blocking a target path `a/b/c.txt`, or vice versa).
- Once verified, applies deletions first (pruning empty parent directories), writes updated blobs from the object store, updates `.mygit/index`, and moves `HEAD` last.

### 6. 3-Way Snapshot Comparison (`status`)
`status` recursively expands the `HEAD` commit's tree into a flat path-to-hash snapshot and runs two comparisons:
- **`HEAD` vs. `index`** → staged additions, modifications, and deletions.
- **`index` vs. `worktree`** → unstaged modifications, deletions, and untracked files.

### 7. Commit Graph Traversal & Symbolic Refs (`log`, `refs`)
- **Commit log**: walks parent commit hashes from `HEAD` using a timestamp-ordered priority queue built on Go's `container/heap`, supporting commits with multiple parents.
- **Ref resolution**: iteratively dereferences symbolic refs (`HEAD` → `ref: refs/heads/<branch>` → commit hash) with a depth guard (`maxDepth = 10`) to prevent reference loops.

---

## Codebase Structure

```text
cmd/mygit/          Entry point
internal/
├── cli/            Command routing and flag parsing
├── porcelain/      High-level workflows (add, status, diff, commit, log, branch, checkout)
├── object/         Blob, tree, and commit encoding + zlib object store
├── index/          Binary DIRC v2 index packer/unpacker
├── tree/           Trie-based recursive tree builder
├── repo/           Repo initialization and symbolic ref resolution
├── revision/       Priority queue for commit graph traversal
├── worktree/       Working directory walker
└── utils/          SHA-1 hashing, path, filesystem, and ANSI color helpers
```
