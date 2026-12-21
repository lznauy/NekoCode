package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// MaxPatchBytes bounds both individual Git output and combined patch reviews.
const MaxPatchBytes = 64 << 20

// Management operations must not execute repository hooks, filters or helpers.
// User shell commands remain governed by the normal execution permission layer.
func git(ctx context.Context, cwd string, input []byte, extraEnv []string, args ...string) ([]byte, error) {
	repo, err := openGit(ctx, cwd)
	if err != nil {
		return nil, err
	}
	return repo.run(ctx, args, input, extraEnv)
}

type gitRepo struct {
	base []string
	env  []string
}

func openGit(ctx context.Context, cwd string) (*gitRepo, error) {
	env := make([]string, 0, len(os.Environ()))
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			env = append(env, e)
		}
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1")
	base := []string{"-C", cwd, "-c", "protocol.allow=never", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.sparseCheckout=false", "-c", "submodule.recurse=false", "-c", "core.untrackedCache=false", "-c", "commit.gpgSign=false"}
	// Whitespace can be significant inside literals and indentation. Both
	// verification and application must reject a concurrently edited line.
	base = append(base, "-c", "apply.ignoreWhitespace=no")
	repo := &gitRepo{base: base, env: env}
	// Config querying does not invoke filters. Exit 1 means no matching keys.
	config, configErr := repo.run(ctx, []string{"config", "--null", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`}, nil, nil)
	if configErr != nil {
		var exit *exec.ExitError
		if !errors.As(configErr, &exit) || exit.ExitCode() != 1 {
			return nil, configErr
		}
	}
	for _, record := range bytes.Split(config, []byte{0}) {
		key, _, ok := strings.Cut(string(record), "\n")
		if !ok {
			continue
		}
		value := ""
		if strings.HasSuffix(key, ".required") {
			value = "false"
		}
		repo.base = append(repo.base, "-c", key+"="+value)
	}
	return repo, nil
}

func (repo *gitRepo) output(ctx context.Context, args ...string) (string, error) {
	data, err := repo.run(ctx, args, nil, nil)
	return strings.TrimSuffix(string(data), "\n"), err
}

func (repo *gitRepo) repository(ctx context.Context) (root, common string, err error) {
	root, err = repo.output(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return
	}
	root, err = canonical(root)
	if err != nil {
		return
	}
	common, err = repo.output(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err == nil {
		common, err = canonical(common)
	}
	return
}

func (repo *gitRepo) command(ctx context.Context, args []string, input []byte, extraEnv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(repo.base), args...)...)
	cmd.Env = append(slices.Clone(repo.env), extraEnv...)
	cmd.Stdin = bytes.NewReader(input)
	return cmd
}

func (repo *gitRepo) run(ctx context.Context, args []string, input []byte, extraEnv []string) ([]byte, error) {
	cmd := repo.command(ctx, args, input, extraEnv)
	var out, stderr bytes.Buffer
	cmd.Stdout = &boundedBuffer{buffer: &out, limit: MaxPatchBytes}
	cmd.Stderr = &boundedBuffer{buffer: &stderr, limit: 64 << 10}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

// Bound binary patches and diagnostics instead of buffering arbitrary repositories.
type boundedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		return 0, fmt.Errorf("git output exceeds size limit: %w", io.ErrShortBuffer)
	}
	return b.buffer.Write(p)
}
