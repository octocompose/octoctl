package publish

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	octoforge "github.com/octocompose/octo/forge"

	octogit "github.com/octocompose/octo/git"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

// ErrAlreadyPublished reports a chart version that already exists on the remote.
var ErrAlreadyPublished = errors.New("chart version already exists on remote")

// PushOptions carries what the chart push command reads.
type PushOptions struct {
	VersionDir string
	Remote     string
	Base       string
	Title      string
	Body       string
	Draft      bool
	DryRun     bool
}

// Push validates, signs, and pushes a chart version dir, or a whole monorepo
// when the dir does not end in <semver>/r<N>, opening one PR per publish branch.
func Push(ctx context.Context, eng *octo.Engine, opts PushOptions) error {
	_, ok := shared.ParseTrailingVersion(opts.VersionDir)
	if !ok {
		return pushAll(ctx, eng, opts)
	}
	return push(ctx, eng, opts)
}

func push(ctx context.Context, eng *octo.Engine, opts PushOptions) error {
	versionDir := opts.VersionDir
	remote := opts.Remote

	_, ok := shared.ParseTrailingVersion(versionDir)
	if !ok {
		return fmt.Errorf("%w: %s must end in <semver>/r<N>", shared.ErrInvalidVersion, versionDir)
	}

	repoRoot := shared.FindChartRepoRoot(versionDir)
	if repoRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", versionDir)
	}

	// Git ops run at the git root with git-root-relative pathspecs; relDir
	// stays module-root-relative and is prefixed for pathspecs.
	gitRoot, err := octogit.ShowToplevel(repoRoot)
	if err != nil {
		return fmt.Errorf("%s is not a Git repository: %w", repoRoot, err)
	}
	modPrefix, err := filepath.Rel(gitRoot, repoRoot)
	if err != nil {
		return err
	}
	modPrefix = filepath.ToSlash(modPrefix)
	if modPrefix == "." {
		modPrefix = ""
	}

	// Read the raw configured URL: the transport URL would apply url.insteadOf
	// rewrites meant for transport, not for forge resolution. A missing remote
	// is tolerated here (immutability falls back to git and finds nothing).
	remoteURL := octogit.RemoteURLRaw(gitRoot, remote)

	// A vendor module root must declare the module path matching the repo's
	// host path (<host>/<owner>/<repo>/<modPrefix>); checked before any fetch
	// so a mismatch fails fast, also in --dry-run.
	if modPrefix != "" && remoteURL != "" {
		repoMod := render.ReadCueModulePath(repoRoot)
		host, ownerRepo := shared.ParseRepoFromURL(remoteURL)
		if host != "" && ownerRepo != "" {
			wantMod := host + "/" + ownerRepo + "/" + modPrefix
			if repoMod != wantMod {
				return fmt.Errorf("module path %q must be %q for the %s/ vendor layout", repoMod, wantMod, modPrefix)
			}
		}
	}

	relDir, err := filepath.Rel(repoRoot, versionDir)
	if err != nil {
		return err
	}
	relDir = filepath.ToSlash(relDir)
	gitPath := shared.PrefixPath(modPrefix, relDir)

	err = render.ValidateChartDir(versionDir, eng.RuntimeExtensions)
	if err != nil {
		return fmt.Errorf("validating CUE in %s: %w", versionDir, err)
	}

	expectedRef, err := expectedChartRef(versionDir)
	if err != nil {
		return err
	}
	err = render.ValidateChartExamples(ctx, eng.Out, versionDir, expectedRef)
	if err != nil {
		return err
	}

	baseBranch := resolveMergeBaseBranch(gitRoot, remote, opts.Base, "")

	err = checkRemoteImmutability(ctx, gitRoot, remoteURL, remote, baseBranch, gitPath)
	if err != nil {
		return err
	}

	// The publish commit stages only gitPath on top of the base branch, so its
	// commit type follows from that one path: history, unless it lands under
	// the signing/ store or on _acl (store edit).
	role := "signer"
	storeDir := shared.PrefixPath(modPrefix, shared.SigningDir)
	if gitPath == storeDir || strings.HasPrefix(gitPath, storeDir+"/") || gitPath == shared.PrefixPath(modPrefix, shared.ACLFile) {
		role = "maintainer"
	}
	fingerprint, err := verifyLocalSigningKeyTrusted(repoRoot, role)
	if err != nil {
		return err
	}

	title := opts.Title
	if title == "" {
		title = fmt.Sprintf("chore(charts): publish %s", gitPath)
	}
	body := opts.Body
	if body == "" {
		body = fmt.Sprintf("Validated by `octoctl octo chart push`:\n\n- CUE package and examples valid\n- %s not present on %s/%s\n- commit signed by %s\n", gitPath, remote, baseBranch, fingerprint)
	}

	if opts.DryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: %s is valid, immutable on %s/%s, and signed by a trusted key; would push branch octo/%s and open a PR\n", gitPath, remote, baseBranch, gitPath)
		return err
	}

	// Commit in a temporary detached worktree so the user's branch and working
	// tree are never touched, then push the worktree HEAD to the publish branch.
	publishBranch := shared.PublishBranch(gitPath)

	tmpParent, err := os.MkdirTemp("", "octoctl-push-*")
	if err != nil {
		return fmt.Errorf("creating temp worktree dir: %w", err)
	}
	workDir := filepath.Join(tmpParent, "wt")
	defer func() {
		_ = os.RemoveAll(tmpParent)
	}()

	err = cloneAtBase(ctx, gitRoot, workDir, remote, baseBranch)
	if err != nil {
		return err
	}

	// Without a remote the base is the local HEAD, which may hold the version.
	dest := filepath.Join(workDir, filepath.FromSlash(gitPath))
	err = os.RemoveAll(dest)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}
	err = os.MkdirAll(filepath.Dir(dest), 0o750)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}
	err = os.CopyFS(dest, os.DirFS(versionDir))
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	err = octogit.Stage(ctx, workDir, gitPath)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	msg := fmt.Sprintf("chore(charts): publish %s", gitPath)
	_, err = octogit.CommitSigned(ctx, workDir, msg)
	if err != nil {
		return fmt.Errorf("creating signed commit: %w", err)
	}

	transportURL, err := octogit.TransportURL(gitRoot, remote)
	if err != nil {
		return fmt.Errorf("resolving transport URL for %s: %w", remote, err)
	}
	err = pushPublishBranch(ctx, eng, gitRoot, workDir, transportURL, remote, publishBranch)
	if err != nil {
		return err
	}

	_, err = openPublishPR(ctx, eng, remoteURL, publishBranch, baseBranch, gitPath, title, body, opts.Draft)
	if err != nil {
		return err
	}

	return maybeDeleteLocalChart(eng, versionDir, gitPath)
}

// maybeDeleteLocalChart asks on an interactive terminal whether to remove the
// pushed version dir locally after a successful publish. Piped stdin (CI)
// never prompts and keeps the chart.
func maybeDeleteLocalChart(eng *octo.Engine, versionDir string, gitPath string) error {
	if !eng.Interactive() {
		return nil
	}

	ans, err := eng.PromptLine(fmt.Sprintf("Delete local chart %s? (y/N)", gitPath), "N")
	if err != nil {
		return err
	}
	if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
		_, err = fmt.Fprintf(eng.Out, "kept local %s\n", gitPath)
		return err
	}

	err = os.RemoveAll(versionDir)
	if err != nil {
		return fmt.Errorf("deleting local %s: %w", versionDir, err)
	}

	_, err = fmt.Fprintf(eng.Out, "deleted local %s\n", gitPath)
	return err
}

// fetchBase updates the remote-tracking ref of the base branch only. Fetching
// the publish branches too would defeat the lease check of the push: it
// compares the remote with what was last seen here. A base missing on the
// remote is left to the caller, which finds no tracking ref.
func fetchBase(ctx context.Context, gitRoot string, remote string, base string) error {
	err := octogit.Fetch(ctx, gitRoot, octogit.FetchOptions{Remote: remote, RefSpec: trackingRefSpec(remote, base)})
	// octo passes on the go-git error, which octoctl must not import.
	if err != nil && !strings.Contains(err.Error(), "couldn't find remote ref") {
		return fmt.Errorf("fetching %s from %s: %w", base, remote, err)
	}
	return nil
}

// pushPublishBranch pushes HEAD of workDir, a clone of gitRoot, to the publish
// branch. A branch somebody else changed is refused.
func pushPublishBranch(ctx context.Context, eng *octo.Engine, gitRoot string, workDir string, transportURL string, remote string, branch string) error {
	err := octogit.PushRef(ctx, workDir, transportURL, remote, "HEAD", branch, true)
	if errors.Is(err, octogit.ErrLeaseRejected) {
		return fmt.Errorf("pushing %s to %s: %w; to overwrite it, run git fetch %s and push again", branch, remote, err, remote)
	}
	if err != nil {
		return fmt.Errorf("pushing %s to %s: %w", branch, remote, err)
	}

	// The push ran in a clone, so record the pushed branch here as git push
	// does: the next push may overwrite it, unless somebody else changed it.
	err = octogit.Fetch(ctx, gitRoot, octogit.FetchOptions{Remote: remote, RefSpec: trackingRefSpec(remote, branch)})
	if err != nil {
		_, err = fmt.Fprintf(eng.Err, "warning: pushed %s, but could not record it locally: %v\n", branch, err)
	}
	return err
}

func trackingRefSpec(remote string, branch string) string {
	return fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)
}

// openPublishPR opens (or finds) the PR for the publish branch via the forge.
// Remotes without a detectable forge are not an error: the branch is already
// pushed, so print a manual hint instead. Returns the PR number (0 when no
// forge was available).
func openPublishPR(ctx context.Context, eng *octo.Engine, remoteURL string, publishBranch string, baseBranch string, gitPath string, title string, body string, draft bool) (int, error) {
	target, err := octoforge.Resolve(ctx, remoteURL, octoforge.Opts{RequireAuth: true})
	if err != nil {
		if errors.Is(err, octoforge.ErrNoForge) {
			_, hintErr := fmt.Fprintf(eng.Out, "pushed %s (no forge detected for %s; open a PR from it manually)\n", publishBranch, remoteURL)
			return 0, hintErr
		}
		return 0, err
	}

	pr, err := target.OpenPR(ctx, publishBranch, baseBranch, title, body, draft)
	if err != nil {
		return 0, err
	}

	_, err = fmt.Fprintf(eng.Out, "opened PR #%d: %s (%s -> %s)\n", pr.Number, pr.HTMLURL, gitPath, baseBranch)
	return pr.Number, err
}

// checkRemoteImmutability rejects a version dir that already exists on the
// remote base branch. When the remote maps to a forge, the check goes through
// the forge contents API; otherwise it falls back to git fetch + ls-tree.
func checkRemoteImmutability(ctx context.Context, repoRoot string, remoteURL string, remote string, branch string, relDir string) error {
	if remoteURL == "" {
		return nil // no remote configured: nothing to check against
	}

	// Only a hit from the forge is conclusive: a private repo without a token
	// answers "not found" too. Everything else falls through to the git fetch +
	// ls-tree check, which uses the same remote via git credentials.
	target, err := octoforge.Resolve(ctx, remoteURL, octoforge.Opts{RequireAuth: false})
	if err == nil {
		exists, checkErr := target.PathExistsOnBranch(ctx, branch, relDir)
		if checkErr == nil && exists {
			return fmt.Errorf("%w: %s already exists on %s/%s (use `octoctl octo chart copy` to bump revision)",
				ErrAlreadyPublished, relDir, remote, branch)
		}
	}

	err = fetchBase(ctx, repoRoot, remote, branch)
	if err != nil {
		return err
	}

	remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, branch)
	if !octogit.RefExists(ctx, repoRoot, remoteRef) {
		return nil
	}

	exists, err := octogit.PathExists(ctx, repoRoot, remoteRef, relDir)
	if err != nil {
		return fmt.Errorf("checking immutability on %s: %w", remoteRef, err)
	}
	if exists {
		return fmt.Errorf("%w: %s already exists on %s/%s (use `octoctl octo chart copy` to bump revision)",
			ErrAlreadyPublished, relDir, remote, branch)
	}

	return nil
}

// verifyLocalSigningKeyTrusted returns the fingerprint of the repo's
// user.signingkey when it holds an active entry for every role in roles.
func verifyLocalSigningKeyTrusted(repoRoot string, roles ...string) (string, error) {
	cfg := octogit.Config{Dir: repoRoot}
	keys, err := octogit.LoadKeysWorktree(cfg)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return "", fmt.Errorf("%w in %s", octogit.ErrNoKeys, filepath.Join(repoRoot, shared.SigningDir))
	}

	return verifyLocalSigningKey(repoRoot, keys, roles...)
}

func verifyLocalSigningKey(repoDir string, keys []octogit.Key, roles ...string) (string, error) {
	signingKey, err := octogit.ConfigValue(repoDir, "user.signingkey")
	if err != nil {
		return "", err
	}
	pubLine, err := trust.ResolveSigningPublicKey(signingKey)
	if err != nil {
		return "", err
	}

	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubLine)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
	if err != nil {
		return "", fmt.Errorf("parsing local public key: %w", err)
	}
	localFP := ssh.FingerprintSHA256(pubKey)

	var listed bool
	for _, k := range keys {
		if k.Fingerprint == localFP {
			listed = true
			break
		}
	}
	if !listed {
		return "", fmt.Errorf("%w: local signing key %s is not listed in signing/", octogit.ErrUntrustedSigner, localFP)
	}

	for _, role := range roles {
		var roleListed, active bool
		for _, k := range keys {
			if k.Fingerprint != localFP || k.Role != role {
				continue
			}
			roleListed = true
			if !k.Revoked(time.Now()) {
				active = true
				break
			}
		}
		if active {
			continue
		}
		if roleListed {
			return "", fmt.Errorf("%w: local signing key %s is revoked", octogit.ErrRevokedSigner, localFP)
		}
		if role == "maintainer" {
			return "", fmt.Errorf("%w: local signing key %s has no maintainer entry", octogit.ErrUnauthorizedStoreEdit, localFP)
		}
		return "", fmt.Errorf("%w: local signing key %s has no signer entry", octogit.ErrUnauthorizedCommit, localFP)
	}

	return localFP, nil
}

// pushBucket is one partition of the pending changes: the repo-wide bucket
// ("global") or one app bucket ("app:<name>").
type pushBucket struct {
	name   string   // "global" or "app:<name>"
	app    string   // app name for app buckets, "" for global
	paths  []string // git-root-relative changed paths
	branch string   // publish branch
	title  string
}

// pushAll runs the partitioned monorepo push over all pending changes under
// dir (whole repo when dir is the module root): one signed commit, branch, and
// PR for the repo-wide bucket (pushed first), then one per changed app.
func pushAll(ctx context.Context, eng *octo.Engine, opts PushOptions) error {
	dir := opts.VersionDir
	remote := opts.Remote

	repoRoot := shared.FindChartRepoRoot(dir)
	if repoRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", dir)
	}
	gitRoot, err := octogit.ShowToplevel(repoRoot)
	if err != nil {
		return fmt.Errorf("%s is not a Git repository: %w", repoRoot, err)
	}
	modPrefix, err := filepath.Rel(gitRoot, repoRoot)
	if err != nil {
		return err
	}
	modPrefix = filepath.ToSlash(modPrefix)
	if modPrefix == "." {
		modPrefix = ""
	}
	if modPrefix != "" {
		return fmt.Errorf("partitioned push is monorepo-only; %s is a vendor module root (%s/)", repoRoot, modPrefix)
	}

	remoteURL := octogit.RemoteURLRaw(gitRoot, remote)

	baseBranch := resolveMergeBaseBranch(gitRoot, remote, opts.Base, "")
	if remoteURL != "" {
		err = fetchBase(ctx, gitRoot, remote, baseBranch)
		if err != nil {
			return err
		}
	}

	scope, err := filepath.Rel(gitRoot, dir)
	if err != nil {
		return err
	}
	scope = filepath.ToSlash(scope)
	if scope == "." {
		scope = ""
	}

	if remoteURL != "" {
		baseRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !octogit.RefExists(ctx, gitRoot, baseRef) {
			return fmt.Errorf("cannot resolve remote base %s on %s after fetch (branch %q missing on the remote?)", baseRef, remote, baseBranch)
		}
	}

	changed, err := pendingChanges(ctx, gitRoot, remote, remoteURL, baseBranch)
	if err != nil {
		return err
	}
	changed = filterUnderScope(changed, scope)
	buckets, err := partitionChanges(changed)
	if err != nil {
		return err
	}
	if len(buckets) == 0 {
		_, err = fmt.Fprintf(eng.Out, "no changes under %s relative to %s/%s\n", dir, remote, baseBranch)
		return err
	}

	// Validation before anything is committed or pushed: module-wide vet,
	// every chart version on disk, signer trust, and per-app immutability.
	err = render.VetModule(repoRoot)
	if err != nil {
		return fmt.Errorf("vetting module %s: %w", repoRoot, err)
	}
	versionDirs, err := shared.ChartVersionDirs(repoRoot)
	if err != nil {
		return err
	}
	for _, verDir := range versionDirs {
		err = render.ValidateChartDir(verDir, eng.RuntimeExtensions)
		if err != nil {
			return fmt.Errorf("validating %s: %w", verDir, err)
		}
	}
	// Each bucket becomes one commit signed by the local key, and the chain
	// rule requires one role per commit: signer for history commits,
	// maintainer for store edits. App buckets are always history; the global
	// bucket is a store edit exactly when it carries signing/ or _acl paths
	// (any non-store paths ride along in that same commit).
	var roles []string
	var storeTouched, appTouched, otherTouched bool
	for _, p := range changed {
		parts := strings.SplitN(p, "/", 3)
		switch {
		case p == shared.SigningDir || strings.HasPrefix(p, shared.SigningDir+"/") || p == shared.ACLFile:
			storeTouched = true
		case len(parts) == 3 && parts[0] == shared.AppsDir:
			appTouched = true
		default:
			otherTouched = true
		}
	}
	if appTouched || (otherTouched && !storeTouched) {
		roles = append(roles, "signer")
	}
	if storeTouched {
		roles = append(roles, "maintainer")
	}
	fingerprint, err := verifyLocalSigningKeyTrusted(repoRoot, roles...)
	if err != nil {
		return err
	}
	for _, b := range buckets {
		if b.app == "" {
			continue
		}
		checked := map[string]struct{}{}
		for _, p := range b.paths {
			_, chartDir, ver, ok := shared.ParseChartPath(p)
			if !ok || ver.Revision < 1 {
				continue
			}
			relDir := chartDir + "/" + ver.String()
			_, done := checked[relDir]
			if done {
				continue
			}
			checked[relDir] = struct{}{}
			err = checkRemoteImmutabilityAddition(ctx, gitRoot, remoteURL, remote, baseBranch, relDir)
			if err != nil {
				return err
			}
		}
	}

	for _, b := range buckets {
		_, _ = fmt.Fprintf(eng.Out, "bucket %s: branch %s (%d paths)\n", b.name, b.branch, len(b.paths))
	}

	if opts.DryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: module vets clean, %d chart versions valid, signer %s trusted; would push %d branch(es) and open PRs\n",
			len(versionDirs), fingerprint, len(buckets))
		return err
	}

	// Global bucket first so app PRs can reference its number.
	globalPR := 0
	ordered := slices.Clone(buckets)
	slices.SortStableFunc(ordered, func(a, b pushBucket) int {
		if (a.app == "") != (b.app == "") {
			if a.app == "" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.app, b.app)
	})
	for _, b := range ordered {
		prNum, err := pushBucketFlow(ctx, eng, gitRoot, remote, remoteURL, baseBranch, b, globalPR, opts.Draft)
		if err != nil {
			return err
		}
		if b.app == "" {
			globalPR = prNum
		}
	}
	return nil
}

// pendingChanges returns the git-root-relative union of committed-unpushed,
// uncommitted, and untracked paths relative to the remote base (HEAD when no
// remote is configured). Callers must ensure the remote base resolves when a
// remote is configured - see pushAll.
func pendingChanges(ctx context.Context, gitRoot string, remote string, remoteURL string, baseBranch string) ([]string, error) {
	base := "HEAD"
	if remoteURL != "" {
		base = fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
	}

	changed, err := octogit.DiffPathsVsBase(ctx, gitRoot, base)
	if err != nil {
		return nil, fmt.Errorf("listing changes against %s: %w", base, err)
	}
	return changed, nil
}

// filterUnderScope keeps only paths under scope ("" keeps everything).
func filterUnderScope(paths []string, scope string) []string {
	if scope == "" {
		return paths
	}
	var out []string
	for _, p := range paths {
		if p == scope || strings.HasPrefix(p, scope+"/") {
			out = append(out, p)
		}
	}
	return out
}

// partitionChanges splits git-root-relative paths into the repo-wide bucket and
// one bucket per app under apps/. A path directly under apps/ (not inside an
// app dir) lands in the global bucket.
func partitionChanges(paths []string) ([]pushBucket, error) {
	byName := map[string]*pushBucket{}
	var order []string
	get := func(name string, app string) *pushBucket {
		b, ok := byName[name]
		if !ok {
			b = &pushBucket{name: name, app: app}
			byName[name] = b
			order = append(order, name)
		}
		return b
	}

	for _, p := range paths {
		parts := strings.SplitN(p, "/", 3)
		if len(parts) == 3 && parts[0] == shared.AppsDir {
			b := get("app:"+parts[1], parts[1])
			b.paths = append(b.paths, p)
			continue
		}
		b := get("global", "")
		b.paths = append(b.paths, p)
	}

	buckets := make([]pushBucket, 0, len(order))
	for _, name := range order {
		b := byName[name]
		branch, title, err := bucketBranchAndTitle(b)
		if err != nil {
			return nil, err
		}
		b.branch, b.title = branch, title
		buckets = append(buckets, *b)
	}
	return buckets, nil
}

// bucketBranchAndTitle picks the publish branch and commit/PR title for a
// bucket: apps keep the full-version form octo/apps/<name>/<semver>/r<N> (the
// highest changed version dir, or just apps/<name> when no version dir
// changed); the repo-wide bucket gets a fresh octo/<8-hex> branch.
func bucketBranchAndTitle(b *pushBucket) (string, string, error) {
	if b.app == "" {
		h, err := randomHex(4)
		if err != nil {
			return "", "", err
		}
		return shared.PublishBranchPrefix + h, "chore(charts): repo-wide changes", nil
	}
	best := ""
	for _, p := range b.paths {
		_, chartDir, ver, ok := shared.ParseChartPath(p)
		if !ok || ver.Revision < 1 {
			continue
		}
		verPath := chartDir + "/" + ver.String()
		if best == "" || shared.CompareVersion(verOf(verPath), verOf(best)) > 0 {
			best = verPath
		}
	}
	gitPath := shared.AppsDir + "/" + b.app
	if best != "" {
		gitPath = best
	}
	return shared.PublishBranch(gitPath), "chore(charts): publish " + gitPath, nil
}

func verOf(verPath string) shared.Version {
	_, _, ver, ok := shared.ParseChartPath(verPath)
	if !ok {
		return shared.Version{}
	}
	return ver
}

// randomHex returns n random bytes as hex (2n chars). A crypto/rand failure is
// surfaced as an error: the random name exists to avoid collisions between
// pushers, so a predictable fallback would defeat it.
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	if err != nil {
		return "", fmt.Errorf("reading random bytes for branch name: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// checkRemoteImmutabilityAddition rejects an added app release path that
// already exists on the remote base branch. Deletions are allowed.
func checkRemoteImmutabilityAddition(ctx context.Context, repoRoot string, remoteURL string, remote string, branch string, gitPath string) error {
	_, statErr := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(gitPath)))
	if errors.Is(statErr, os.ErrNotExist) {
		// Deleted locally: removal PRs are allowed, immutability covers additions only.
		return nil
	}
	if statErr != nil {
		return statErr
	}
	return checkRemoteImmutability(ctx, repoRoot, remoteURL, remote, branch, gitPath)
}

// pushBucketFlow stages the bucket's working-tree state in a temp detached
// worktree, commits it signed, pushes the publish branch, and opens the PR.
func pushBucketFlow(ctx context.Context, eng *octo.Engine, gitRoot string, remote string, remoteURL string, baseBranch string, b pushBucket, globalPR int, draft bool) (int, error) {
	tmpParent, err := os.MkdirTemp("", "octoctl-push-*")
	if err != nil {
		return 0, fmt.Errorf("creating temp worktree dir: %w", err)
	}
	workDir := filepath.Join(tmpParent, "wt")
	defer func() {
		_ = os.RemoveAll(tmpParent)
	}()

	err = cloneAtBase(ctx, gitRoot, workDir, remote, baseBranch)
	if err != nil {
		return 0, err
	}

	err = stagePaths(workDir, gitRoot, b.paths)
	if err != nil {
		return 0, err
	}

	// By path: a tracked file the user's excludes match is still published.
	err = octogit.Stage(ctx, workDir, b.paths...)
	if err != nil {
		return 0, fmt.Errorf("staging %s: %w", b.name, err)
	}

	_, err = octogit.CommitSigned(ctx, workDir, b.title)
	if err != nil {
		return 0, fmt.Errorf("creating signed commit for %s: %w", b.name, err)
	}

	transportURL, err := octogit.TransportURL(gitRoot, remote)
	if err != nil {
		return 0, fmt.Errorf("resolving transport URL for %s: %w", remote, err)
	}
	err = pushPublishBranch(ctx, eng, gitRoot, workDir, transportURL, remote, b.branch)
	if err != nil {
		return 0, err
	}

	body := "Changed paths:\n\n"
	for _, p := range b.paths {
		body += "- " + p + "\n"
	}
	body += "\nValidated by `octoctl octo chart push` (module-wide CUE vet, chart validation).\n"
	if b.app != "" && globalPR > 0 {
		body += fmt.Sprintf("\n> Note: this PR might depend on #%d (repository-global changes).\n", globalPR)
	}

	return openPublishPR(ctx, eng, remoteURL, b.branch, baseBranch, strings.Join(b.paths, ", "), b.title, body, draft)
}

// cloneAtBase clones gitRoot into workDir, which stands in for a linked
// worktree so the user's branch and files are never touched, and checks out the
// fetched base branch, so local commits stay out of the publish branch. A repo
// without that remote branch starts at HEAD.
func cloneAtBase(ctx context.Context, gitRoot string, workDir string, remote string, baseBranch string) error {
	err := octogit.CloneLocal(ctx, gitRoot, workDir)
	if err != nil {
		return fmt.Errorf("creating temp worktree: %w", err)
	}
	base := "refs/remotes/" + remote + "/" + baseBranch
	if !octogit.RefExists(ctx, gitRoot, base) {
		base = "HEAD"
	}
	baseSHA, err := octogit.ResolveRevision(ctx, gitRoot, base)
	if err != nil {
		return err
	}
	err = octogit.ResetHardTo(ctx, workDir, baseSHA)
	if err != nil {
		return fmt.Errorf("checking out %s in temp worktree: %w", base, err)
	}

	return nil
}

// stagePaths materializes the working-tree state of paths into workDir: files
// present in the source tree are copied, paths deleted locally are removed.
func stagePaths(workDir string, srcRoot string, paths []string) error {
	for _, p := range paths {
		src := filepath.Join(srcRoot, filepath.FromSlash(p))
		dst := filepath.Join(workDir, filepath.FromSlash(p))
		info, err := os.Stat(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				rmErr := os.RemoveAll(dst)
				if rmErr != nil {
					return fmt.Errorf("removing deleted %s: %w", p, rmErr)
				}
				continue
			}
			return err
		}
		if info.IsDir() {
			continue
		}
		err = os.MkdirAll(filepath.Dir(dst), 0o750)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("reading %s: %w", p, err)
		}
		err = os.WriteFile(dst, data, info.Mode().Perm()) //nolint:gosec // paths come from git diff output, confined to the worktree
		if err != nil {
			return fmt.Errorf("writing %s: %w", p, err)
		}
	}
	return nil
}

// expectedChartRef computes the remote ref a version directory must be pinned
// to in its own deployment examples: <module>/<app-path>@<semver>/r<N>.
func expectedChartRef(versionDir string) (string, error) {
	ver, ok := shared.ParseTrailingVersion(versionDir)
	if !ok {
		return "", fmt.Errorf("%w: %s must end in <semver>/r<N>", shared.ErrInvalidVersion, versionDir)
	}
	repoRoot := shared.FindChartRepoRoot(versionDir)
	if repoRoot == "" {
		return "", fmt.Errorf("no cue.mod/module.cue found above %s", versionDir)
	}

	appDir := filepath.Dir(filepath.Dir(versionDir))
	relApp, err := filepath.Rel(repoRoot, appDir)
	if err != nil {
		return "", err
	}
	repoMod := render.ReadCueModulePath(repoRoot)
	chartRef := strings.TrimRight(repoMod, "/") + "/" + filepath.ToSlash(relApp)
	if relApp == "." {
		chartRef = repoMod
	}
	return chartRef + "@" + ver.String(), nil
}
