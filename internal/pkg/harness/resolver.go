package harness

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/publicerror"
	"github.com/psyb0t/peen/internal/pkg/workspacefs"
)

const (
	agentsFileName              = "AGENTS.md"
	agentsDirectoryName         = ".agents"
	claudeDirectoryName         = ".claude"
	rulesDirectoryName          = "rules"
	skillsDirectoryName         = "skills"
	learnedDirectoryName        = "learned"
	agentsSubdirectory          = "agents"
	eventHandlersSubdirectory   = "events"
	hooksFileName               = "hooks.yaml"
	skillFileName               = "SKILL.md"
	agentsFileExtension         = ".md"
	rootDirectory               = "/"
	manifestVersion             = 1
	embeddedInstructionPriority = -1

	// homeDirectoryAlias is the shorthand a caller may use for the running
	// user's home directory. Only a leading "~" or "~/" expands; "~"
	// elsewhere in a path is a literal character, since it is legal in a
	// filename and rewriting it there would corrupt a real path.
	homeDirectoryAlias      = "~"
	homeDirectoryAliasSlash = "~/"

	// maxNestedDirectories bounds the walk for AGENTS.md files below the
	// workspace, which runs at the start of every turn.
	maxNestedDirectories   = 10000
	hiddenDirectoryPrefix  = "."
	nodeModulesDirectory   = "node_modules"
	vendorDirectory        = "vendor"
	nestedWalkLimitMessage = "nested AGENTS.md search hit the directory limit"

	// maxRuleDirectoryDepth bounds how deep rule files may be grouped in
	// subdirectories of rules/.
	maxRuleDirectoryDepth = 8
)

// Resolver discovers the layered harness context for one workspace at a time.
type Resolver struct {
	memoryLayers   []workspacefs.Reader
	filesystem     workspacefs.Reader
	configRoot     string
	limits         Limits
	disabledSkills []string
	disabledAgents []string

	// learnedDirectory is the global learned directory, read right after
	// the config layer. Empty when the caller set none.
	learnedDirectory string

	withoutCoreInstructions bool

	// systemAgent makes this resolver serve the system agent alone.
	systemAgent *SystemAgentPaths
}

func (r Resolver) coreSelection() coreSelection {
	return coreSelection{
		disabledSkills:      r.disabledSkills,
		disabledAgents:      r.disabledAgents,
		withoutInstructions: r.withoutCoreInstructions,
	}
}

type resolutionState struct {
	reader                 workspacefs.Reader
	limits                 Limits
	files                  int
	totalBytes             int64
	filesystemInstructions int
	filesystemSkills       map[string]struct{}
	filesystemAgents       map[string]struct{}
	instructions           []Instruction
	skills                 map[string]discoveredSkill
	agents                 map[string]Agent
	eventHandlers          map[string]EventHandler
	hooks                  []Hook
	warnings               []Warning
}

type discoveredSkill struct {
	skill   Skill
	content string

	// learned marks a skill from a learned directory, which never replaces
	// a skill of the same name that the user wrote.
	learned bool
}

type manifestSnapshot struct {
	Version       int             `json:"version"`
	ConfigRoot    string          `json:"configRoot"`
	Workspace     string          `json:"workspace"`
	Instructions  []Instruction   `json:"instructions"`
	Skills        []Skill         `json:"skills"`
	Agents        []Agent         `json:"agents"`
	EventHandlers []EventHandler  `json:"eventHandlers"`
	Hooks         []Hook          `json:"hooks"`
	Manifest      []ManifestEntry `json:"manifest"`
	Warnings      []Warning       `json:"warnings"`
}

// NewResolver builds a resolver whose config root is always the first layer.
// Options may remove core skills and agents from every snapshot it builds.
func NewResolver(
	configRoot string,
	limits Limits,
	options ...ResolverOption,
) (Resolver, error) {
	settings := resolverSettings{}
	for _, option := range options {
		option(&settings)
	}

	if err := validateDisabledCore(settings); err != nil {
		return Resolver{}, ctxerrors.Wrap(
			joinOptionsError(err),
			"validate disabled core names",
		)
	}

	resolvedConfigRoot, err := canonicalDirectory(configRoot)
	if err != nil {
		return Resolver{}, ctxerrors.Wrap(
			err,
			"canonicalize harness config root",
		)
	}

	resolvedLimits := limits.withDefaults()
	if err := resolvedLimits.validate(); err != nil {
		return Resolver{}, ctxerrors.Wrap(
			err,
			"validate harness resolver limits",
		)
	}

	return Resolver{
		memoryLayers:   settings.memoryLayers,
		filesystem:     settings.filesystem,
		configRoot:     resolvedConfigRoot,
		limits:         resolvedLimits,
		disabledSkills: settings.disabledSkills,
		disabledAgents: settings.disabledAgents,
		systemAgent:    settings.systemAgent,

		learnedDirectory:        settings.learnedDirectory,
		withoutCoreInstructions: settings.withoutCoreInstructions,
	}, nil
}

// discoverConfigLayer reads the config layer and then the global learned
// directory from the host filesystem, both at the config layer's priority.
// The default global learned directory is the config layer's own
// .agents/learned, which the config layer has already read.
func (r Resolver) discoverConfigLayer(state *resolutionState) error {
	if err := state.discoverLayer(r.configRoot, 0, true); err != nil {
		return ctxerrors.Wrap(err, "discover config layer")
	}

	if r.learnedDirectory == "" {
		return nil
	}

	learned, found, err := optionalCanonicalPath(r.learnedDirectory)
	if err != nil {
		state.warn(SourceKindRule, r.learnedDirectory, err)

		return nil
	}

	if !found {
		return nil
	}

	configLearned, _, err := optionalCanonicalPath(filepath.Join(
		r.configRoot,
		agentsDirectoryName,
		learnedDirectoryName,
	))
	if err != nil {
		return ctxerrors.Wrap(err, "resolve config layer learned directory")
	}

	if learned == configLearned {
		return nil
	}

	return state.discoverLearned(learned, "", 0)
}

// Resolve rebuilds the harness snapshot for the selected workspace.
func (r Resolver) Resolve(workspace string) (Snapshot, error) {
	if r.systemAgent != nil {
		return r.resolveSystemAgent(workspace)
	}

	if r.filesystem != nil {
		return r.resolveVirtual(workspace)
	}

	resolvedWorkspace, err := canonicalDirectory(workspace)
	if err != nil {
		return Snapshot{}, ctxerrors.Wrap(err, "canonicalize harness workspace")
	}

	layers, err := resolutionLayers(r.configRoot, resolvedWorkspace)
	if err != nil {
		return Snapshot{}, ctxerrors.Wrap(
			err,
			"build harness resolution layers",
		)
	}

	state := newResolutionState(r.limits)
	if err := state.discoverEmbedded(r.coreSelection()); err != nil {
		return Snapshot{}, ctxerrors.Wrap(err, "discover embedded harness")
	}

	if err := r.discoverLayers(state, layers); err != nil {
		return Snapshot{}, err
	}

	if err := state.discoverNestedInstructions(
		resolvedWorkspace,
		r.configRoot,
		len(layers),
	); err != nil {
		return Snapshot{}, ctxerrors.Wrap(
			err,
			"discover nested instruction files",
		)
	}

	if err := r.discoverMemoryLayers(state, len(layers)+1); err != nil {
		return Snapshot{}, err
	}

	snapshot, err := state.snapshot(r.configRoot, resolvedWorkspace)
	if err != nil {
		return Snapshot{}, ctxerrors.Wrap(err, "build harness snapshot")
	}

	return snapshot, nil
}

// discoverLayers reads the config layer and then each workspace ancestor, in
// order, with the ancestor's index as its priority.
func (r Resolver) discoverLayers(
	state *resolutionState,
	layers []string,
) error {
	for priority, layer := range layers {
		if layer == r.configRoot {
			if err := r.discoverConfigLayer(state); err != nil {
				return err
			}

			continue
		}

		if err := state.discoverLayer(layer, priority, false); err != nil {
			return ctxerrors.Wrapf(err, "discover harness layer %s", layer)
		}
	}

	return nil
}

func canonicalDirectory(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ctxerrors.Wrap(ErrInvalidPath, "path is empty")
	}

	expandedPath, err := expandHome(path)
	if err != nil {
		return "", ctxerrors.Wrap(err, "expand home directory")
	}

	absolutePath, err := filepath.Abs(expandedPath)
	if err != nil {
		return "", ctxerrors.Wrap(err, "make path absolute")
	}

	canonicalPath, err := filepath.EvalSymlinks(absolutePath)
	if err != nil {
		return "", wrapPathError(err, "resolve path symlinks")
	}

	info, err := os.Stat(canonicalPath)
	if err != nil {
		return "", wrapPathError(err, "stat path")
	}

	if !info.IsDir() {
		return "", ctxerrors.Wrap(ErrNotDirectory, "path is not a directory")
	}

	return canonicalPath, nil
}

// expandHome resolves a leading "~" to the running user's home directory.
// "~user" (another user's home) is rejected rather than silently
// mis-resolved, and a path with no leading "~" is returned unchanged.
func expandHome(path string) (string, error) {
	if path == homeDirectoryAlias {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ctxerrors.Wrap(err, "resolve user home directory")
		}

		return home, nil
	}

	if rest, ok := strings.CutPrefix(path, homeDirectoryAliasSlash); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ctxerrors.Wrap(err, "resolve user home directory")
		}

		return filepath.Join(home, rest), nil
	}

	if strings.HasPrefix(path, homeDirectoryAlias) {
		return "", ctxerrors.Wrap(
			ErrUnsupportedHomeReference,
			"another user's home directory is not supported",
		)
	}

	return path, nil
}

func resolutionLayers(configRoot string, workspace string) ([]string, error) {
	ancestors, err := workspaceAncestors(workspace)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "discover workspace ancestors")
	}

	layers := make([]string, 0, len(ancestors)+1)

	layers = append(layers, configRoot)
	for _, ancestor := range ancestors {
		if ancestor == configRoot {
			continue
		}

		layers = append(layers, ancestor)
	}

	return layers, nil
}

func workspaceAncestors(workspace string) ([]string, error) {
	ancestors := make([]string, 0)

	current := workspace
	for {
		ancestors = append(ancestors, current)
		if current == rootDirectory {
			break
		}

		parent := filepath.Dir(current)
		if parent == current {
			return nil, ctxerrors.Wrap(
				ErrInvalidPath,
				"workspace has no filesystem root",
			)
		}

		current = parent
	}

	reverseStrings(ancestors)

	return ancestors, nil
}

func reverseStrings(values []string) {
	left := 0

	right := len(values) - 1
	for left < right {
		values[left], values[right] = values[right], values[left]
		left++
		right--
	}
}

func newResolutionState(limits Limits) *resolutionState {
	return &resolutionState{
		limits:           limits,
		filesystemSkills: make(map[string]struct{}),
		filesystemAgents: make(map[string]struct{}),
		skills:           make(map[string]discoveredSkill),
		agents:           make(map[string]Agent),
		eventHandlers:    make(map[string]EventHandler),
	}
}

func (s *resolutionState) discoverEmbedded(core coreSelection) error {
	if !core.withoutInstructions {
		if err := s.discoverEmbeddedInstructions(); err != nil {
			return err
		}
	}

	for _, asset := range embeddedSkillAssets() {
		if slices.Contains(core.disabledSkills, asset.name) {
			continue
		}

		if err := s.discoverEmbeddedSkill(asset); err != nil {
			return err
		}
	}

	for _, asset := range embeddedAgentAssets() {
		if slices.Contains(core.disabledAgents, asset.name) {
			continue
		}

		if err := s.discoverEmbeddedAgent(asset); err != nil {
			return err
		}
	}

	return nil
}

func (s *resolutionState) discoverEmbeddedInstructions() error {
	instructions, err := embeddedHarnessAsset(embeddedInstructionAsset)
	if err != nil {
		return ctxerrors.Wrap(err, "read embedded instructions")
	}

	if strings.TrimSpace(instructions) == "" {
		return ctxerrors.Wrap(
			ErrInvalidInstruction,
			"embedded instructions are empty",
		)
	}

	s.instructions = append(s.instructions, Instruction{
		Kind:     SourceKindInstruction,
		Source:   embeddedInstructionSource,
		Priority: embeddedInstructionPriority,
		Content:  instructions,
		Hash:     hashString(instructions),
	})

	return nil
}

func (s *resolutionState) discoverEmbeddedSkill(
	asset embeddedSkillAsset,
) error {
	content, err := embeddedHarnessAsset(asset.asset)
	if err != nil {
		return ctxerrors.Wrapf(err, "read embedded skill %s", asset.name)
	}

	metadata, err := parseSkillDocument(content)
	if err != nil {
		return ctxerrors.Wrapf(err, "validate embedded skill %s", asset.name)
	}

	if metadata.Name != asset.name {
		return ctxerrors.Wrapf(
			ErrInvalidSkill,
			"embedded skill name %s does not match %s",
			metadata.Name,
			asset.name,
		)
	}

	if err := s.registerSkill(
		CorePrefix+asset.name,
		metadata,
		asset.source,
		asset.directory,
		content,
		false,
	); err != nil {
		return ctxerrors.Wrapf(err, "register embedded skill %s", asset.name)
	}

	return nil
}

func (s *resolutionState) discoverEmbeddedAgent(
	asset embeddedAgentAsset,
) error {
	content, err := embeddedHarnessAsset(asset.asset)
	if err != nil {
		return ctxerrors.Wrapf(err, "read embedded agent %s", asset.name)
	}

	metadata, instructions, err := parseAgentDocument(content)
	if err != nil {
		return ctxerrors.Wrapf(err, "validate embedded agent %s", asset.name)
	}

	allowedTools, err := parseAgentAllowedTools(metadata.AllowedTools)
	if err != nil {
		return ctxerrors.Wrapf(
			err,
			"parse embedded agent %s allowed tools",
			asset.name,
		)
	}

	if metadata.Name != asset.name {
		return ctxerrors.Wrapf(
			ErrInvalidAgent,
			"embedded agent name %s does not match %s",
			metadata.Name,
			asset.name,
		)
	}

	address := CorePrefix + metadata.Name
	s.agents[address] = Agent{
		Name:         address,
		Description:  metadata.Description,
		Source:       asset.source,
		Instructions: instructions,
		AllowedTools: allowedTools,
		Hash:         hashString(content),
	}

	return nil
}

func (s *resolutionState) discoverLayer(
	layer string,
	priority int,
	configLayer bool,
) error {
	if err := s.requireReadableLayer(layer); err != nil {
		return ctxerrors.Wrap(err, "read harness layer")
	}

	if err := s.discoverOptional(
		SourceKindInstruction,
		filepath.Join(layer, agentsFileName),
		func() error { return s.discoverInstructions(layer, priority) },
	); err != nil {
		return ctxerrors.Wrap(err, "discover instruction file")
	}

	if err := s.discoverRules(
		layer,
		layerRuleBase(layer, configLayer),
		priority,
	); err != nil {
		return ctxerrors.Wrap(err, "discover rule files")
	}

	if err := s.discoverSkillsDirectory(
		filepath.Join(layer, claudeDirectoryName, skillsDirectoryName),
		false,
	); err != nil {
		return ctxerrors.Wrap(err, "discover Claude-compatible skills")
	}

	return s.discoverAgentsDirectory(layer, priority, configLayer)
}

func (s *resolutionState) discoverAgentsDirectory(
	layer string,
	priority int,
	configLayer bool,
) error {
	agentsDirectoryPath := filepath.Join(layer, agentsDirectoryName)

	agentsDirectory, found, err := s.optionalDirectory(agentsDirectoryPath)
	if err != nil {
		if warningErr := s.discoverOptional(
			SourceKindInstruction,
			agentsDirectoryPath,
			func() error { return err },
		); warningErr != nil {
			return ctxerrors.Wrap(warningErr, "discover agents directory")
		}

		return nil
	}

	if !found {
		return nil
	}

	if err := s.discoverSkillsDirectory(
		filepath.Join(agentsDirectory, skillsDirectoryName),
		false,
	); err != nil {
		return ctxerrors.Wrap(err, "discover skills")
	}

	if err := s.discoverLearned(
		filepath.Join(agentsDirectory, learnedDirectoryName),
		layerRuleBase(layer, configLayer),
		priority,
	); err != nil {
		return ctxerrors.Wrap(err, "discover learned directory")
	}

	if err := s.discoverNamedAgents(agentsDirectory); err != nil {
		return ctxerrors.Wrap(err, "discover named agents")
	}

	if err := s.discoverEventHandlers(agentsDirectory); err != nil {
		return ctxerrors.Wrap(err, "discover event handlers")
	}

	if err := s.discoverOptional(
		SourceKindHook,
		filepath.Join(agentsDirectory, hooksFileName),
		func() error {
			return s.discoverHooks(agentsDirectory, priority, configLayer)
		},
	); err != nil {
		return ctxerrors.Wrap(err, "discover hooks")
	}

	return nil
}

func (s *resolutionState) discoverOptional(
	kind SourceKind,
	source string,
	discover func() error,
) error {
	err := discover()
	if err == nil {
		return nil
	}

	if !isIgnorableOptionalError(err) {
		return err
	}

	s.warn(kind, source, err)

	return nil
}

func isIgnorableOptionalError(err error) bool {
	if errors.Is(err, ErrResourceLimit) {
		return false
	}

	return errors.Is(err, ErrInvalidInstruction) ||
		errors.Is(err, ErrInvalidSkill) ||
		errors.Is(err, ErrInvalidAgent) ||
		errors.Is(err, ErrInvalidEventHandler) ||
		errors.Is(err, ErrInvalidHook) ||
		errors.Is(err, ErrInvalidPath) ||
		errors.Is(err, ErrNotDirectory) ||
		errors.Is(err, ErrUnreadableLayer)
}

func (s *resolutionState) discoverInstructions(
	layer string,
	priority int,
) error {
	source, content, found, err := s.readOptionalFile(
		filepath.Join(layer, agentsFileName),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "read instruction file")
	}

	if !found {
		return nil
	}

	if strings.TrimSpace(content) == "" {
		return ctxerrors.Wrap(
			ErrInvalidInstruction,
			"instruction file is empty",
		)
	}

	if s.filesystemInstructions >= s.limits.MaxInstructions {
		return ctxerrors.Wrap(ErrResourceLimit, "instruction limit exceeded")
	}

	s.instructions = append(s.instructions, Instruction{
		Kind:     SourceKindInstruction,
		Source:   source,
		Priority: priority,
		Content:  content,
		Hash:     hashString(content),
	})
	s.filesystemInstructions++

	return nil
}

// discoverNestedInstructions loads every AGENTS.md below the workspace,
// parents before children, after all layers. Each one is scoped to its own
// directory, following the agents.md convention that the file closest to the
// code being changed wins. Hidden directories, dependency trees, symlinked
// directories, and the config directory, which is already its own layer, are
// not searched. A file that cannot be used, and every file past a resource
// limit, is reported as a warning instead of failing the turn, because a
// large tree is not a broken workspace.
func (s *resolutionState) discoverNestedInstructions(
	workspace string,
	configRoot string,
	priority int,
) error {
	directories := 0

	walkErr := s.walkDir(
		workspace,
		func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				s.warn(SourceKindInstruction, path, err)

				return skipUnreadable(entry)
			}

			if !entry.IsDir() || path == workspace {
				return nil
			}

			if path == configRoot || isSkippedNestedDirectory(entry.Name()) {
				return fs.SkipDir
			}

			directories++
			if directories > maxNestedDirectories {
				s.warn(
					SourceKindInstruction,
					path,
					ctxerrors.Wrap(ErrResourceLimit, nestedWalkLimitMessage),
				)

				return fs.SkipAll
			}

			return s.discoverNestedInstruction(workspace, path, priority)
		},
	)
	if walkErr != nil {
		return ctxerrors.Wrap(walkErr, "walk workspace for nested instructions")
	}

	return nil
}

func (s *resolutionState) discoverNestedInstruction(
	workspace string,
	directory string,
	priority int,
) error {
	path := filepath.Join(directory, agentsFileName)

	err := s.discoverOptional(
		SourceKindInstruction,
		path,
		func() error {
			return s.discoverScopedInstructions(workspace, directory, priority)
		},
	)
	if errors.Is(err, ErrResourceLimit) {
		s.warn(SourceKindInstruction, path, err)

		return fs.SkipAll
	}

	if err != nil {
		return ctxerrors.Wrap(err, "discover nested instruction file")
	}

	return nil
}

func (s *resolutionState) discoverScopedInstructions(
	workspace string,
	directory string,
	priority int,
) error {
	before := len(s.instructions)

	if err := s.discoverInstructions(directory, priority); err != nil {
		return err
	}

	if len(s.instructions) == before {
		return nil
	}

	scope, err := filepath.Rel(workspace, directory)
	if err != nil {
		return ctxerrors.Wrap(err, "scope nested instruction file")
	}

	s.instructions[before].Scope = filepath.ToSlash(scope)

	return nil
}

func (s *resolutionState) warn(kind SourceKind, source string, err error) {
	s.warnings = append(s.warnings, Warning{
		Kind:   kind,
		Source: source,
		// Warnings reach clients in harness.warning frames, so the reason
		// carries no source locations.
		Reason: publicerror.Message(err),
	})
}

// skipUnreadable keeps a walk going past a directory it could not read.
func skipUnreadable(entry fs.DirEntry) error {
	if entry != nil && entry.IsDir() {
		return fs.SkipDir
	}

	return nil
}

func isSkippedNestedDirectory(name string) bool {
	return strings.HasPrefix(name, hiddenDirectoryPrefix) ||
		name == nodeModulesDirectory ||
		name == vendorDirectory
}

// discoverRules loads compatible and Peen-native modular rule files after a
// layer's AGENTS.md. Rules are all additive, unlike skills and named agents,
// because each is standing context rather than one named definition. base is
// the directory a scoped rule's patterns are relative to, or empty when the
// resolved directory is.
func (s *resolutionState) discoverRules(
	layer string,
	base string,
	priority int,
) error {
	ruleDirectories := []string{
		filepath.Join(layer, claudeDirectoryName, rulesDirectoryName),
		filepath.Join(layer, agentsDirectoryName, rulesDirectoryName),
	}

	for _, directory := range ruleDirectories {
		location := ruleLocation{base: base, priority: priority}
		if err := s.discoverRuleDirectory(directory, location); err != nil {
			return ctxerrors.Wrap(err, "discover rule directory")
		}
	}

	return nil
}

// layerRuleBase is the directory a layer's scoped rules match against: the
// layer itself, or empty for the config layer, whose rules match the resolved
// directory.
func layerRuleBase(layer string, configLayer bool) string {
	if configLayer {
		return ""
	}

	return layer
}

// discoverLearned reads one learned directory: rules/ and skills/ the agent
// wrote for itself. Its rules are named learned/<name>, after the layer's own
// rules, and its skills never replace a skill of the same name a user wrote.
func (s *resolutionState) discoverLearned(
	directory string,
	base string,
	priority int,
) error {
	location := ruleLocation{
		base:     base,
		priority: priority,
		prefix:   learnedDirectoryName,
	}

	if err := s.discoverRuleDirectory(
		filepath.Join(directory, rulesDirectoryName),
		location,
	); err != nil {
		return ctxerrors.Wrap(err, "discover learned rules")
	}

	if err := s.discoverSkillsDirectory(
		filepath.Join(directory, skillsDirectoryName),
		true,
	); err != nil {
		return ctxerrors.Wrap(err, "discover learned skills")
	}

	return nil
}

// ruleLocation is where a rule directory sits: the base its scoped rules
// match against, the layer priority, and its path below the rules directory.
type ruleLocation struct {
	base     string
	priority int
	prefix   string
	depth    int
}

func (l ruleLocation) child(name string) ruleLocation {
	l.prefix = path.Join(l.prefix, name)
	l.depth++

	return l
}

func (s *resolutionState) discoverRuleDirectory(
	directory string,
	location ruleLocation,
) error {
	rulesDirectory, found, err := s.optionalDirectory(directory)
	if err != nil {
		return s.discoverOptional(SourceKindRule, directory, func() error {
			return ctxerrors.Wrap(err, "resolve rule directory")
		})
	}

	if !found {
		return nil
	}

	entries, err := s.sortedDirectoryEntries(
		rulesDirectory,
		s.limits.MaxDirectoryEntries,
	)
	if err != nil {
		return s.discoverOptional(SourceKindRule, rulesDirectory, func() error {
			return ctxerrors.Wrap(err, "read rule directory")
		})
	}

	for _, entry := range entries {
		entryPath := filepath.Join(rulesDirectory, entry.Name())

		if entry.IsDir() {
			if err := s.discoverRuleSubdirectory(
				entryPath,
				location.child(entry.Name()),
			); err != nil {
				return err
			}

			continue
		}

		if filepath.Ext(entry.Name()) != agentsFileExtension {
			continue
		}

		if err := s.discoverOptional(
			SourceKindRule,
			entryPath,
			func() error {
				return s.discoverRule(rulesDirectory, entry.Name(), location)
			},
		); err != nil {
			return ctxerrors.Wrap(err, "discover rule file")
		}
	}

	return nil
}

// discoverRuleSubdirectory reads a directory below rules/, which groups rule
// files as Claude Code allows. Nesting deeper than maxRuleDirectoryDepth is
// reported and skipped.
func (s *resolutionState) discoverRuleSubdirectory(
	directory string,
	location ruleLocation,
) error {
	if location.depth > maxRuleDirectoryDepth {
		return s.discoverOptional(SourceKindRule, directory, func() error {
			return ctxerrors.Wrap(
				ErrInvalidInstruction,
				"rule directory nesting is too deep",
			)
		})
	}

	return s.discoverRuleDirectory(directory, location)
}

func (s *resolutionState) discoverRule(
	rulesDirectory string,
	entryName string,
	location ruleLocation,
) error {
	source, content, found, err := s.readOptionalFile(
		filepath.Join(rulesDirectory, entryName),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "read rule file")
	}

	if !found {
		return ctxerrors.Wrap(ErrInvalidInstruction, "rule file is missing")
	}

	document, frontMatterErr := parseRuleDocument(content)
	if frontMatterErr != nil {
		s.warn(SourceKindRule, source, frontMatterErr)
	}

	if strings.TrimSpace(document.body) == "" {
		return ctxerrors.Wrap(ErrInvalidInstruction, "rule file is empty")
	}

	if s.filesystemInstructions >= s.limits.MaxInstructions {
		return ctxerrors.Wrap(ErrResourceLimit, "instruction limit exceeded")
	}

	instruction := Instruction{
		Kind:     SourceKindRule,
		Source:   source,
		Priority: location.priority,
		Content:  document.body,
		Hash:     hashString(content),
		Name: path.Join(
			location.prefix,
			strings.TrimSuffix(entryName, agentsFileExtension),
		),
	}

	if len(document.paths) > 0 {
		instruction.Paths = document.paths
		instruction.Base = location.base
	}

	s.instructions = append(s.instructions, instruction)
	s.filesystemInstructions++

	return nil
}

func (s *resolutionState) discoverSkillsDirectory(
	skillsDirectory string,
	learned bool,
) error {
	resolvedDirectory, found, err := s.optionalDirectory(skillsDirectory)
	if err != nil {
		return s.discoverOptional(
			SourceKindSkill,
			skillsDirectory,
			func() error {
				return ctxerrors.Wrap(err, "discover skills directory")
			},
		)
	}

	if !found {
		return nil
	}

	entries, err := s.sortedDirectoryEntries(
		resolvedDirectory,
		s.limits.MaxDirectoryEntries,
	)
	if err != nil {
		return s.discoverOptional(
			SourceKindSkill,
			resolvedDirectory,
			func() error {
				return ctxerrors.Wrap(err, "read skills directory")
			},
		)
	}

	for _, entry := range entries {
		// A plain file, such as a README or an editor backup, is not a skill.
		// A symlink may point at a skill directory, so discoverSkill decides.
		if !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
			continue
		}

		if err := s.discoverOptional(
			SourceKindSkill,
			filepath.Join(resolvedDirectory, entry.Name()),
			func() error {
				return s.discoverSkill(
					resolvedDirectory,
					entry.Name(),
					learned,
				)
			},
		); err != nil {
			return ctxerrors.Wrap(err, "discover skill")
		}
	}

	return nil
}

func (s *resolutionState) discoverSkill(
	skillsDirectory string,
	entryName string,
	learned bool,
) error {
	skillDirectory, err := s.canonicalDirectory(
		filepath.Join(skillsDirectory, entryName),
	)
	if err != nil {
		return ctxerrors.Wrap(ErrInvalidSkill, "skill entry is not a directory")
	}

	source, content, found, err := s.readOptionalFile(
		filepath.Join(skillDirectory, skillFileName),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "read skill file")
	}

	if !found {
		return ctxerrors.Wrapf(
			ErrInvalidSkill,
			"skill directory %s has no SKILL.md",
			filepath.Join(agentsDirectoryName, skillsDirectoryName, entryName),
		)
	}

	metadata, err := parseSkillDocument(content)
	if err != nil {
		return ctxerrors.Wrap(err, "validate skill document")
	}

	if metadata.Name != entryName {
		return ctxerrors.Wrap(
			ErrInvalidSkill,
			"skill name does not match directory",
		)
	}

	if err := s.refuseLearnedReplacement(metadata.Name, learned); err != nil {
		return err
	}

	if err := s.registerSkill(
		metadata.Name,
		metadata,
		source,
		skillDirectory,
		content,
		true,
	); err != nil {
		return ctxerrors.Wrap(err, "register skill")
	}

	discovered := s.skills[metadata.Name]
	discovered.learned = learned
	s.skills[metadata.Name] = discovered

	return nil
}

// refuseLearnedReplacement keeps a learned skill from replacing a skill of
// the same name that a user wrote in an earlier layer.
func (s *resolutionState) refuseLearnedReplacement(
	name string,
	learned bool,
) error {
	existing, found := s.skills[name]
	if !learned || !found || existing.learned {
		return nil
	}

	return ctxerrors.Wrapf(
		ErrInvalidSkill,
		"learned skill %s does not replace the skill in %s",
		name,
		existing.skill.Source,
	)
}

// registerSkill stores one skill under its address: the bare name for a
// custom skill, the core-prefixed name for an embedded one. That keeps a
// custom skill and a core skill of the same name side by side.
func (s *resolutionState) registerSkill(
	address string,
	metadata skillFrontMatter,
	source string,
	directory string,
	content string,
	filesystemDiscovered bool,
) error {
	if filesystemDiscovered {
		if _, exists := s.filesystemSkills[metadata.Name]; !exists &&
			len(s.filesystemSkills) >= s.limits.MaxSkills {
			return ctxerrors.Wrap(ErrResourceLimit, "skill limit exceeded")
		}

		s.filesystemSkills[metadata.Name] = struct{}{}
	}

	s.skills[address] = discoveredSkill{
		skill: Skill{
			Name:          address,
			Description:   metadata.Description,
			Source:        source,
			Directory:     directory,
			Hash:          hashString(content),
			Metadata:      cloneSkillData(metadata.Metadata),
			Homepage:      metadata.Homepage,
			Permissions:   cloneSkillData(metadata.Permissions),
			UserInvocable: metadata.UserInvocable,
			License:       metadata.License,
			Compatibility: metadata.Compatibility,
			AllowedTools:  metadata.AllowedTools,
		},
		content: content,
	}

	return nil
}

func (s *resolutionState) discoverOptionalMarkdownDirectory(
	kind SourceKind,
	directory, directoryDescription, entryDescription string,
	discover func(directory, entryName string) error,
) error {
	resolvedDirectory, found, err := s.optionalDirectory(directory)
	if err != nil {
		return s.discoverOptional(
			kind,
			directory,
			func() error {
				return ctxerrors.Wrapf(
					err,
					"discover %s directory",
					directoryDescription,
				)
			},
		)
	}

	if !found {
		return nil
	}

	entries, err := s.sortedDirectoryEntries(
		resolvedDirectory,
		s.limits.MaxDirectoryEntries,
	)
	if err != nil {
		return s.discoverOptional(
			kind,
			resolvedDirectory,
			func() error {
				return ctxerrors.Wrapf(
					err,
					"read %s directory",
					directoryDescription,
				)
			},
		)
	}

	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != agentsFileExtension {
			continue
		}

		entryName := entry.Name()
		if err := s.discoverOptional(
			kind,
			filepath.Join(resolvedDirectory, entryName),
			func() error {
				return discover(resolvedDirectory, entryName)
			},
		); err != nil {
			return ctxerrors.Wrapf(err, "discover %s", entryDescription)
		}
	}

	return nil
}

func (s *resolutionState) discoverNamedAgents(agentsDirectory string) error {
	return s.discoverOptionalMarkdownDirectory(
		SourceKindAgent,
		filepath.Join(agentsDirectory, agentsSubdirectory),
		"named agents",
		"named agent",
		s.discoverNamedAgent,
	)
}

func (s *resolutionState) discoverNamedAgent(
	agentsDirectory string,
	entryName string,
) error {
	source, content, found, err := s.readOptionalFile(
		filepath.Join(agentsDirectory, entryName),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "read named agent file")
	}

	if !found {
		return ctxerrors.Wrap(ErrInvalidAgent, "named agent file is missing")
	}

	metadata, body, err := parseAgentDocument(content)
	if err != nil {
		return ctxerrors.Wrap(err, "validate named agent document")
	}

	allowedTools, err := parseAgentAllowedTools(metadata.AllowedTools)
	if err != nil {
		return ctxerrors.Wrap(err, "parse named agent allowed tools")
	}

	nameFromFile := strings.TrimSuffix(entryName, agentsFileExtension)
	if metadata.Name != nameFromFile {
		return ctxerrors.Wrap(
			ErrInvalidAgent,
			"named agent name does not match file",
		)
	}

	if IsReservedAgentName(metadata.Name) {
		return ctxerrors.Wrapf(
			ErrInvalidAgent,
			"named agent name %q is reserved",
			metadata.Name,
		)
	}

	if _, exists := s.filesystemAgents[metadata.Name]; !exists &&
		len(s.filesystemAgents) >= s.limits.MaxAgents {
		return ctxerrors.Wrap(ErrResourceLimit, "named agent limit exceeded")
	}

	s.filesystemAgents[metadata.Name] = struct{}{}
	s.agents[metadata.Name] = Agent{
		Name:         metadata.Name,
		Description:  metadata.Description,
		Source:       source,
		Instructions: body,
		AllowedTools: allowedTools,
		Hash:         hashString(content),
	}

	return nil
}

func (s *resolutionState) discoverEventHandlers(agentsDirectory string) error {
	return s.discoverOptionalMarkdownDirectory(
		SourceKindEventHandler,
		filepath.Join(agentsDirectory, eventHandlersSubdirectory),
		"event handlers",
		"event handler",
		s.discoverEventHandler,
	)
}

func (s *resolutionState) discoverEventHandler(
	eventHandlersDirectory string,
	entryName string,
) error {
	source, content, found, err := s.readOptionalFile(
		filepath.Join(eventHandlersDirectory, entryName),
	)
	if err != nil {
		return ctxerrors.Wrap(err, "read event handler file")
	}

	if !found {
		return ctxerrors.Wrap(
			ErrInvalidEventHandler,
			"event handler file is missing",
		)
	}

	metadata, body, err := parseEventHandlerDocument(content)
	if err != nil {
		return ctxerrors.Wrap(err, "validate event handler document")
	}

	typeFromFile := strings.TrimSuffix(entryName, agentsFileExtension)
	if metadata.Type != typeFromFile {
		return ctxerrors.Wrap(
			ErrInvalidEventHandler,
			"event handler type does not match file",
		)
	}

	if _, exists := s.eventHandlers[metadata.Type]; !exists &&
		len(s.eventHandlers) >= s.limits.MaxEventHandlers {
		return ctxerrors.Wrap(ErrResourceLimit, "event handler limit exceeded")
	}

	s.eventHandlers[metadata.Type] = EventHandler{
		Type:         metadata.Type,
		Agent:        metadata.Agent,
		Delivery:     metadata.Delivery,
		Source:       source,
		Instructions: body,
		Hash:         hashString(content),
	}

	return nil
}

func (s *resolutionState) readOptionalFile(
	path string,
) (string, string, bool, error) {
	canonicalPath, found, err := s.optionalCanonicalPath(path)
	if err != nil {
		return "", "", false, ctxerrors.Wrap(err, "resolve file symlinks")
	}

	if !found {
		return "", "", false, nil
	}

	if s.files >= s.limits.MaxFiles {
		return "", "", false, ctxerrors.Wrap(
			ErrResourceLimit,
			"file count limit exceeded",
		)
	}

	remainingBytes := s.limits.MaxTotalContextBytes - s.totalBytes
	readLimit := min(s.limits.MaxFileBytes, remainingBytes)

	content, err := s.readRegularFileLimited(canonicalPath, readLimit)
	if err != nil {
		return "", "", false, ctxerrors.Wrap(err, "read bounded file")
	}

	if err := s.consumeFile(int64(len(content))); err != nil {
		return "", "", false, ctxerrors.Wrap(err, "consume discovered file")
	}

	return canonicalPath, string(content), true, nil
}

func (s *resolutionState) ensureFileSize(fileSize int64) error {
	if fileSize > s.limits.MaxFileBytes {
		return ctxerrors.Wrap(
			ErrResourceLimit,
			"individual file size limit exceeded",
		)
	}

	return nil
}

func (s *resolutionState) consumeFile(fileSize int64) error {
	if s.files >= s.limits.MaxFiles {
		return ctxerrors.Wrap(ErrResourceLimit, "file count limit exceeded")
	}

	if err := s.ensureFileSize(fileSize); err != nil {
		return ctxerrors.Wrap(err, "validate consumed file size")
	}

	if fileSize > s.limits.MaxTotalContextBytes-s.totalBytes {
		return ctxerrors.Wrap(
			ErrResourceLimit,
			"total context byte limit exceeded",
		)
	}

	s.files++
	s.totalBytes += fileSize

	return nil
}

func readRegularFileLimited(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, wrapPathError(err, "open file")
	}

	info, statErr := file.Stat()
	if statErr != nil {
		return nil, closeFile(file, wrapPathError(statErr, "stat open file"))
	}

	if !info.Mode().IsRegular() {
		return nil, closeFile(file, ctxerrors.Wrap(
			ErrUnreadableLayer,
			"discovered file is not regular",
		))
	}

	if info.Size() > maxBytes {
		return nil, closeFile(file, ctxerrors.Wrap(
			ErrResourceLimit,
			"discovered file exceeds remaining byte limit",
		))
	}

	content, exceeded, readErr := readLimited(file, maxBytes)
	if readErr != nil {
		return nil, closeFile(file, ctxerrors.Wrap(readErr, "read file"))
	}

	if exceeded {
		return nil, closeFile(file, ctxerrors.Wrap(
			ErrResourceLimit,
			"discovered file grew beyond remaining byte limit",
		))
	}

	if closeErr := closeFile(file, nil); closeErr != nil {
		return nil, closeErr
	}

	return content, nil
}

func readLimited(reader io.Reader, maxBytes int64) ([]byte, bool, error) {
	content, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, false, ctxerrors.Wrap(err, "read limited content")
	}

	if int64(len(content)) > maxBytes {
		return nil, true, nil
	}

	return content, false, nil
}

func closeFile(file *os.File, previousError error) error {
	if err := file.Close(); err != nil {
		return errors.Join(previousError, wrapPathError(err, "close file"))
	}

	return previousError
}

func optionalDirectory(path string) (string, bool, error) {
	canonicalPath, found, err := optionalCanonicalPath(path)
	if err != nil {
		return "", false, ctxerrors.Wrap(err, "resolve directory symlinks")
	}

	if !found {
		return "", false, nil
	}

	info, err := os.Stat(canonicalPath)
	if err != nil {
		return "", false, wrapPathError(err, "stat directory")
	}

	if !info.IsDir() {
		return "", false, ctxerrors.Wrap(
			ErrUnreadableLayer,
			"discovered directory is not a directory",
		)
	}

	return canonicalPath, true, nil
}

func optionalCanonicalPath(path string) (string, bool, error) {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}

		return "", false, wrapPathError(err, "lstat optional path")
	}

	canonicalPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, wrapPathError(err, "resolve optional path symlinks")
	}

	return canonicalPath, true, nil
}

func sortedDirectoryEntries(
	directory string,
	maxEntries int,
) ([]os.DirEntry, error) {
	directoryHandle, err := os.Open(directory)
	if err != nil {
		return nil, wrapPathError(err, "open directory")
	}

	readLimit := maxEntries
	if maxEntries < int(^uint(0)>>1) {
		readLimit++
	}

	entries, readErr := directoryHandle.ReadDir(readLimit)

	closeErr := closeFile(directoryHandle, nil)
	if readErr != nil {
		return nil, errors.Join(
			wrapPathError(readErr, "read directory"),
			closeErr,
		)
	}

	if closeErr != nil {
		return nil, closeErr
	}

	if len(entries) > maxEntries {
		return nil, ctxerrors.Wrap(
			ErrResourceLimit,
			"directory entry limit exceeded",
		)
	}

	sort.Slice(entries, func(left, right int) bool {
		return entries[left].Name() < entries[right].Name()
	})

	return entries, nil
}

// requireReadableLayer checks the directory that supplies optional harness
// files before treating any child as optional. A workspace Peen cannot read is
// not an invalid optional definition. It is an unusable workspace and must
// stop the turn.
func requireReadableLayer(directory string) error {
	directoryHandle, err := os.Open(directory)
	if err != nil {
		return wrapPathError(err, "open harness layer")
	}

	_, readErr := directoryHandle.ReadDir(1)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return closeFile(
			directoryHandle,
			wrapPathError(readErr, "read harness layer"),
		)
	}

	return closeFile(directoryHandle, nil)
}

func (s *resolutionState) snapshot(
	configRoot string,
	workspace string,
) (Snapshot, error) {
	s.warnUnknownSkillReferences()
	s.resolveRuleBases(workspace)

	skills, skillContents := resolvedSkills(s.skills)
	agents := resolvedAgents(s.agents)
	eventHandlers := resolvedEventHandlers(s.eventHandlers)
	hooks := cloneHooks(s.hooks)
	manifest := resolvedManifest(
		s.instructions,
		skills,
		agents,
		eventHandlers,
		hooks,
	)

	hash, err := snapshotHash(
		configRoot,
		workspace,
		s.instructions,
		skills,
		agents,
		eventHandlers,
		hooks,
		manifest,
		s.warnings,
	)
	if err != nil {
		return Snapshot{}, ctxerrors.Wrap(err, "hash resolved harness snapshot")
	}

	return Snapshot{
		configRoot:    configRoot,
		workspace:     workspace,
		hash:          hash,
		instructions:  cloneInstructions(s.instructions),
		skills:        cloneSkills(skills),
		agents:        cloneAgents(agents),
		eventHandlers: cloneEventHandlers(eventHandlers),
		hooks:         hooks,
		manifest:      append([]ManifestEntry(nil), manifest...),
		warnings:      append([]Warning(nil), s.warnings...),
		skillContents: skillContents,
		skillBudget:   s.limits.MaxFileBytes,
	}, nil
}

// resolveRuleBases points every scoped rule from the configuration directory
// or a caller's in-memory layer at the resolved directory, the way Claude Code
// matches user-level rules against the session's working directory.
func (s *resolutionState) resolveRuleBases(workspace string) {
	for index := range s.instructions {
		instruction := &s.instructions[index]
		if !instruction.IsScoped() {
			continue
		}

		isHostWorkspace := filepath.IsAbs(workspace)
		if instruction.Base == "" ||
			(isHostWorkspace && !filepath.IsAbs(instruction.Base)) {
			instruction.Base = workspace
		}
	}
}

// warnUnknownSkillReferences reports every :name in a skill body that names no
// skill in the final skill set, so a typo shows up when the harness loads and
// not only when the skill is used.
func (s *resolutionState) warnUnknownSkillReferences() {
	resolved := Snapshot{skills: make([]Skill, 0, len(s.skills))}
	contents := make(map[string]string, len(s.skills))

	for _, name := range sortedMapKeys(s.skills) {
		discovered := s.skills[name]
		resolved.skills = append(resolved.skills, discovered.skill)
		contents[name] = discovered.content
	}

	resolved.skillContents = contents

	for _, skill := range resolved.skills {
		for _, reference := range resolved.unknownSkillReferences(
			contents[skill.Name],
		) {
			s.warn(
				SourceKindSkill,
				skill.Source,
				ctxerrors.Wrapf(
					ErrSkillNotFound,
					"skill references unknown skill :%s",
					reference,
				),
			)
		}
	}
}

func resolvedSkills(
	skills map[string]discoveredSkill,
) ([]Skill, map[string]string) {
	names := sortedMapKeys(skills)
	resolved := make([]Skill, 0, len(names))

	contents := make(map[string]string, len(names))
	for _, name := range names {
		discovered := skills[name]
		resolved = append(resolved, cloneSkill(discovered.skill))
		contents[name] = discovered.content
	}

	return resolved, contents
}

func resolvedAgents(agents map[string]Agent) []Agent {
	names := sortedMapKeys(agents)

	resolved := make([]Agent, 0, len(names))
	for _, name := range names {
		resolved = append(resolved, agents[name])
	}

	return resolved
}

func resolvedEventHandlers(
	eventHandlers map[string]EventHandler,
) []EventHandler {
	types := sortedMapKeys(eventHandlers)

	resolved := make([]EventHandler, 0, len(types))
	for _, eventType := range types {
		resolved = append(resolved, eventHandlers[eventType])
	}

	return resolved
}

func resolvedManifest(
	instructions []Instruction,
	skills []Skill,
	agents []Agent,
	eventHandlers []EventHandler,
	hooks []Hook,
) []ManifestEntry {
	manifestCapacity := len(instructions) + len(skills) + len(agents) +
		len(eventHandlers) + len(hooks)

	manifest := make([]ManifestEntry, 0, manifestCapacity)
	for _, instruction := range instructions {
		manifest = append(manifest, ManifestEntry{
			Kind:     instruction.kind(),
			Name:     instruction.Name,
			Source:   instruction.Source,
			Priority: instruction.Priority,
			Hash:     instruction.Hash,
		})
	}

	for _, skill := range skills {
		manifest = append(manifest, ManifestEntry{
			Kind:   SourceKindSkill,
			Name:   skill.Name,
			Source: skill.Source,
			Hash:   skill.Hash,
		})
	}

	for _, agent := range agents {
		manifest = append(manifest, ManifestEntry{
			Kind:   SourceKindAgent,
			Name:   agent.Name,
			Source: agent.Source,
			Hash:   agent.Hash,
		})
	}

	for _, eventHandler := range eventHandlers {
		manifest = append(manifest, ManifestEntry{
			Kind:   SourceKindEventHandler,
			Name:   eventHandler.Type,
			Source: eventHandler.Source,
			Hash:   eventHandler.Hash,
		})
	}

	for _, hook := range hooks {
		manifest = append(manifest, ManifestEntry{
			Kind:     SourceKindHook,
			Name:     string(hook.Event),
			Source:   hook.Source,
			Priority: hook.Priority,
			Hash:     hook.Hash,
		})
	}

	return manifest
}

func snapshotHash(
	configRoot string,
	workspace string,
	instructions []Instruction,
	skills []Skill,
	agents []Agent,
	eventHandlers []EventHandler,
	hooks []Hook,
	manifest []ManifestEntry,
	warnings []Warning,
) (string, error) {
	manifestData := manifestSnapshot{
		Version:       manifestVersion,
		ConfigRoot:    configRoot,
		Workspace:     workspace,
		Instructions:  instructions,
		Skills:        skills,
		Agents:        agents,
		EventHandlers: eventHandlers,
		Hooks:         hooks,
		Manifest:      manifest,
		Warnings:      warnings,
	}
	//nolint:musttag // Internal hash includes typed contract values.
	encoded, err := json.Marshal(manifestData)
	if err != nil {
		return "", ctxerrors.Wrap(err, "marshal harness manifest")
	}

	return hashString(string(encoded)), nil
}

func sortedMapKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}

func wrapPathError(err error, operation string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ctxerrors.Wrap(errors.Join(ErrInvalidPath, err), operation)
	}

	return ctxerrors.Wrap(errors.Join(ErrUnreadableLayer, err), operation)
}
