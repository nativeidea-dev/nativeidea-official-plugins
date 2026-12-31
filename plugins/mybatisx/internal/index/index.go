package index

import (
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	cfgparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/config"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

var releaseMemRunning atomic.Bool

// ReleaseMemory drains cached gotreesitter arenas, runs a GC cycle, and hints the Go
// runtime to return freed heap pages promptly to the operating system. Concurrent calls
// are coalesced so repeated resets/reindexes do not pile up GC cycles.
func ReleaseMemory() {
	if !releaseMemRunning.CompareAndSwap(false, true) {
		return
	}
	defer releaseMemRunning.Store(false)
	javaparser.DrainPools()
	runtime.GC()
	debug.FreeOSMemory()
}

// BuiltinTypeAliases covers standard MyBatis built-in type aliases (case-insensitive keys).
var BuiltinTypeAliases = map[string]string{
	"_byte":      "byte",
	"_long":      "long",
	"_short":     "short",
	"_int":       "int",
	"_integer":   "int",
	"_double":    "double",
	"_float":     "float",
	"_boolean":   "boolean",
	"string":     "java.lang.String",
	"byte":       "java.lang.Byte",
	"long":       "java.lang.Long",
	"short":      "java.lang.Short",
	"int":        "java.lang.Integer",
	"integer":    "java.lang.Integer",
	"double":     "java.lang.Double",
	"float":      "java.lang.Float",
	"boolean":    "java.lang.Boolean",
	"date":       "java.util.Date",
	"decimal":    "java.math.BigDecimal",
	"bigdecimal": "java.math.BigDecimal",
	"biginteger": "java.math.BigInteger",
	"object":     "java.lang.Object",
	"map":        "java.util.Map",
	"hashmap":    "java.util.HashMap",
	"list":       "java.util.List",
	"arraylist":  "java.util.ArrayList",
	"collection": "java.util.Collection",
	"iterator":   "java.util.Iterator",
}

// Store is a concurrency-safe in-memory bidirectional index of Java/Kotlin types,
// MyBatis/MyBatis-Plus Mappers, Mapper XML files, TypeAliases, and Spring/MyBatis configs.
type Store struct {
	mu sync.RWMutex

	projectRoot string
	trusted     bool
	generation  uint64
	fileReader  func(relPath string) (string, bool)

	javaFiles    map[string]*model.JavaFile
	xmlMappers   map[string]*model.XMLMapper
	configFiles  map[string]model.ProjectConfig
	dirtyFiles   map[string]struct{}
	deletedFiles map[string]struct{}

	// Derived maps rebuilt on mutation.
	projectCfg     model.ProjectConfig
	typesByFQN     map[string]*model.JavaType
	typesBySimple  map[string][]*model.JavaType
	mappersByFQN   map[string]*model.JavaType
	xmlByNamespace map[string][]*model.XMLMapper
	aliases        map[string]string // lowercase alias -> FQN
}

// NewStore creates an empty initialized Store.
func NewStore() *Store {
	s := &Store{
		javaFiles:    make(map[string]*model.JavaFile),
		xmlMappers:   make(map[string]*model.XMLMapper),
		configFiles:  make(map[string]model.ProjectConfig),
		dirtyFiles:   make(map[string]struct{}),
		deletedFiles: make(map[string]struct{}),
	}
	s.rebuildLocked()
	return s
}

// SetFileReader installs an optional bounded on-demand workspace file reader used by
// interactive features (such as live DB SQL diagnostics or fallback hover/definition)
// when active editor text is not supplied directly.
func (s *Store) SetFileReader(fn func(relPath string) (string, bool)) {
	s.mu.Lock()
	s.fileReader = fn
	s.mu.Unlock()
}

// ReadFileText reads a single workspace-relative file on demand via the installed reader.
// It rejects empty paths, NUL bytes, absolute/UNC/drive-prefixed paths, and any raw or
// cleaned parent-directory traversal segments.
func (s *Store) ReadFileText(relPath string) (string, bool) {
	raw := strings.ReplaceAll(strings.TrimSpace(relPath), `\`, "/")
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.HasPrefix(raw, "/") || hasDrivePrefix(raw) {
		return "", false
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", false
		}
	}
	norm := NormalizePath(raw)
	if norm == "" || norm == "." || norm == ".." || strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "../") || strings.Contains(norm, "/../") || hasDrivePrefix(norm) {
		return "", false
	}
	s.mu.RLock()
	fn := s.fileReader
	s.mu.RUnlock()
	if fn == nil {
		return "", false
	}
	return fn(norm)
}

// Reset clears the index, increments generation to invalidate in-flight cold starts,
// and sets project root and trust state.
func (s *Store) Reset(projectRoot string, trusted bool) {
	s.mu.Lock()
	hadData := len(s.javaFiles) > 0 || len(s.xmlMappers) > 0 || len(s.configFiles) > 0
	s.generation++
	s.projectRoot = projectRoot
	s.trusted = trusted
	s.javaFiles = make(map[string]*model.JavaFile)
	s.xmlMappers = make(map[string]*model.XMLMapper)
	s.configFiles = make(map[string]model.ProjectConfig)
	s.dirtyFiles = make(map[string]struct{})
	s.deletedFiles = make(map[string]struct{})
	s.rebuildLocked()
	s.mu.Unlock()
	if hadData {
		ReleaseMemory()
	}
}

// SetTrusted updates the workspace trust flag.
func (s *Store) SetTrusted(trusted bool) {
	s.mu.Lock()
	s.trusted = trusted
	s.mu.Unlock()
}

// Trusted reports whether the active project is trusted.
func (s *Store) Trusted() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.trusted
}

// ProjectRoot returns the indexed project root path.
func (s *Store) ProjectRoot() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projectRoot
}

// ColdStart discovers and indexes Java, Kotlin, XML, and Spring/MyBatis config files
// via nativeidea.workspace.v1 findFiles + readFile. It guards against concurrent Reset
// via generation tracking and preserves live UpdateFile/RemoveFile edits made in flight.
func (s *Store) ColdStart(client *pluginapi.Client) error {
	if client == nil {
		return nil
	}
	s.mu.RLock()
	startGen := s.generation
	s.mu.RUnlock()

	resp, err := client.FindWorkspaceFiles(pluginapi.WorkspaceFindFilesRequest{
		IncludeGlobs: []string{
			"**/*.java",
			"**/*.kt",
			"**/*.xml",
			"**/application*.yml",
			"**/application*.yaml",
			"**/application*.properties",
		},
		ExcludeGlobs: []string{
			"**/target/**",
			"**/build/**",
			"**/.git/**",
			"**/node_modules/**",
			"**/.idea/**",
		},
		MaxResults: 20000,
	})
	if err != nil {
		return err
	}

	javaFiles := make(map[string]*model.JavaFile)
	xmlMappers := make(map[string]*model.XMLMapper)
	configFiles := make(map[string]model.ProjectConfig)
	intern := model.NewStringInterner(4096)
	indexedCount := 0

	for _, rel := range resp.Files {
		norm := NormalizePath(rel)
		if !isRelevantFile(norm) {
			continue
		}
		fileResp, err := client.ReadWorkspaceFile(pluginapi.WorkspaceReadFileRequest{
			Path:         norm,
			PreferBuffer: true,
			MaxBytes:     2 << 20,
		})
		if err != nil {
			continue
		}
		indexIntoMaps(norm, fileResp.Text, intern, javaFiles, xmlMappers, configFiles)
		indexedCount++
	}
	// Release the temporary string-interning table before rebuilding derived maps.
	intern = nil

	s.mu.Lock()
	if s.generation != startGen {
		s.mu.Unlock()
		if indexedCount > 0 {
			ReleaseMemory()
		}
		// Superseded by a newer Reset/project switch; discard stale snapshot.
		return nil
	}
	// Preserve any live edits made while ColdStart was running, and respect deletions.
	for p := range s.deletedFiles {
		delete(javaFiles, p)
		delete(xmlMappers, p)
		delete(configFiles, p)
	}
	for p := range s.dirtyFiles {
		delete(javaFiles, p)
		delete(xmlMappers, p)
		delete(configFiles, p)
		if jf, ok := s.javaFiles[p]; ok {
			javaFiles[p] = jf
		}
		if xm, ok := s.xmlMappers[p]; ok {
			xmlMappers[p] = xm
		}
		if cf, ok := s.configFiles[p]; ok {
			configFiles[p] = cf
		}
	}
	s.javaFiles = javaFiles
	s.xmlMappers = xmlMappers
	s.configFiles = configFiles
	s.rebuildLocked()
	s.mu.Unlock()

	if indexedCount > 0 {
		ReleaseMemory()
	}
	return nil
}

// UpdateFile incrementally re-parses a single changed or opened file and updates derived maps.
func (s *Store) UpdateFile(relPath, text string) {
	norm := NormalizePath(relPath)
	if norm == "" || !isRelevantFile(norm) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.javaFiles, norm)
	delete(s.xmlMappers, norm)
	delete(s.configFiles, norm)
	indexIntoMaps(norm, text, nil, s.javaFiles, s.xmlMappers, s.configFiles)
	s.dirtyFiles[norm] = struct{}{}
	delete(s.deletedFiles, norm)
	s.rebuildLocked()
}

// RemoveFile removes a deleted file from the index.
func (s *Store) RemoveFile(relPath string) {
	norm := NormalizePath(relPath)
	if norm == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.javaFiles, norm)
	delete(s.xmlMappers, norm)
	delete(s.configFiles, norm)
	delete(s.dirtyFiles, norm)
	s.deletedFiles[norm] = struct{}{}
	s.rebuildLocked()
}

func indexIntoMaps(
	norm, text string,
	intern *model.StringInterner,
	javaFiles map[string]*model.JavaFile,
	xmlMappers map[string]*model.XMLMapper,
	configFiles map[string]model.ProjectConfig,
) {
	lower := strings.ToLower(norm)
	base := path.Base(lower)
	switch {
	case strings.HasSuffix(lower, ".java"), strings.HasSuffix(lower, ".kt"):
		javaFiles[norm] = javaparser.ParseForIndex(norm, text, intern)
	case strings.HasSuffix(lower, ".xml"):
		xm := xmlparser.ParseForIndex(norm, text, intern)
		if xm.IsMapper {
			xmlMappers[norm] = xm
		}
		if cfg, ok := cfgparser.ParseMyBatisConfigXML(text); ok {
			configFiles[norm] = cfg
		}
	case (strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")) && strings.HasPrefix(base, "application"):
		configFiles[norm] = cfgparser.ParseApplicationYAML(text)
	case strings.HasSuffix(lower, ".properties") && strings.HasPrefix(base, "application"):
		configFiles[norm] = cfgparser.ParseApplicationProperties(text)
	}
}

func isRelevantFile(norm string) bool {
	if norm == "" || isIgnoredBuildPath(norm) {
		return false
	}
	lower := strings.ToLower(norm)
	base := path.Base(lower)
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") || strings.HasSuffix(lower, ".xml") {
		if base == "pom.xml" || base == "logback.xml" || base == "logback-spring.xml" {
			return false
		}
		return true
	}
	if strings.HasPrefix(base, "application") &&
		(strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".properties")) {
		return true
	}
	return false
}

func isIgnoredBuildPath(norm string) bool {
	for _, seg := range strings.Split(strings.ToLower(norm), "/") {
		switch seg {
		case "target", "build", ".git", "node_modules", ".idea":
			return true
		}
	}
	return false
}

func (s *Store) rebuildLocked() {
	s.projectCfg = model.NewProjectConfig()
	s.typesByFQN = make(map[string]*model.JavaType)
	s.typesBySimple = make(map[string][]*model.JavaType)
	s.mappersByFQN = make(map[string]*model.JavaType)
	s.xmlByNamespace = make(map[string][]*model.XMLMapper)
	s.aliases = make(map[string]string, len(BuiltinTypeAliases)+32)

	for k, v := range BuiltinTypeAliases {
		s.aliases[k] = v
	}

	// Merge config files deterministically by sorted path.
	cfgPaths := make([]string, 0, len(s.configFiles))
	for p := range s.configFiles {
		cfgPaths = append(cfgPaths, p)
	}
	slices.Sort(cfgPaths)
	for _, p := range cfgPaths {
		cfgparser.Merge(&s.projectCfg, s.configFiles[p])
	}
	for k, v := range s.projectCfg.ExplicitAliases {
		s.aliases[strings.ToLower(k)] = v
	}

	// Index XML mappers by namespace (sorted by file path for deterministic ordering).
	xmlPaths := make([]string, 0, len(s.xmlMappers))
	for p := range s.xmlMappers {
		xmlPaths = append(xmlPaths, p)
	}
	slices.Sort(xmlPaths)
	for _, p := range xmlPaths {
		xm := s.xmlMappers[p]
		if xm != nil && xm.IsMapper && xm.Namespace != "" {
			s.xmlByNamespace[xm.Namespace] = append(s.xmlByNamespace[xm.Namespace], xm)
		}
	}

	// Index Java/Kotlin types.
	javaPaths := make([]string, 0, len(s.javaFiles))
	for p := range s.javaFiles {
		javaPaths = append(javaPaths, p)
	}
	slices.Sort(javaPaths)
	for _, p := range javaPaths {
		jf := s.javaFiles[p]
		if jf == nil {
			continue
		}
		for _, jt := range jf.Types {
			s.typesByFQN[jt.FQN] = jt
			s.typesBySimple[jt.Name] = append(s.typesBySimple[jt.Name], jt)

			// Identify Mappers: @Mapper, extends BaseMapper<T>, or referenced by an XML namespace.
			if jt.Kind == "interface" {
				if jt.HasMapperAnno || jt.ExtendsBaseMP || len(s.xmlByNamespace[jt.FQN]) > 0 {
					s.mappersByFQN[jt.FQN] = jt
				}
			}

			// Register @Alias annotations.
			if jt.Alias != "" {
				s.aliases[strings.ToLower(jt.Alias)] = jt.FQN
			}

			// Register type-aliases-package matches.
			for _, pkgPattern := range s.projectCfg.TypeAliasesPackages {
				if matchesPackagePattern(jt.Package, pkgPattern) {
					aliasKey := strings.ToLower(jt.Name)
					if _, exists := s.aliases[aliasKey]; !exists {
						s.aliases[aliasKey] = jt.FQN
					}
				}
			}
		}
	}
}

// Stats returns counts of indexed Mappers and Mapper XML files.
func (s *Store) Stats() (mappers, xmls int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.mappersByFQN), len(s.xmlMappers)
}

// ProjectConfig returns a copy of the merged MyBatis/Spring configuration.
func (s *Store) ProjectConfig() model.ProjectConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projectCfg
}

// JavaFile returns the parsed Java/Kotlin file at relPath, if indexed.
func (s *Store) JavaFile(relPath string) *model.JavaFile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.javaFiles[NormalizePath(relPath)]
}

// XMLMapper returns the parsed Mapper XML at relPath, if indexed.
func (s *Store) XMLMapper(relPath string) *model.XMLMapper {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.xmlMappers[NormalizePath(relPath)]
}

// MapperByFQN looks up a Mapper interface by its fully qualified name.
func (s *Store) MapperByFQN(fqn string) *model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.mappersByFQN[fqn]; ok {
		return m
	}
	if jt, ok := s.typesByFQN[fqn]; ok && jt.Kind == "interface" {
		return jt
	}
	return nil
}

// TypeByFQN looks up any parsed Java/Kotlin type by FQN.
func (s *Store) TypeByFQN(fqn string) *model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.typesByFQN[fqn]
}

// ResolveMapperForType resolves a field type (FQN or simple name) to a known Mapper interface.
func (s *Store) ResolveMapperForType(fqn, simple string) *model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.mappersByFQN[fqn]; ok {
		return m
	}
	if list := s.typesBySimple[simple]; len(list) > 0 {
		for _, jt := range list {
			if _, ok := s.mappersByFQN[jt.FQN]; ok {
				return jt
			}
		}
	}
	return nil
}

// IsMapper reports whether fqn is recognized as a MyBatis/MyBatis-Plus Mapper interface.
func (s *Store) IsMapper(fqn string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.mappersByFQN[fqn]
	return ok
}

// AllMappers returns all indexed Mapper interfaces sorted by FQN.
func (s *Store) AllMappers() []*model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.JavaType, 0, len(s.mappersByFQN))
	for _, m := range s.mappersByFQN {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b *model.JavaType) int {
		return strings.Compare(a.FQN, b.FQN)
	})
	return out
}

// AllXMLMappers returns all indexed Mapper XML files sorted by file path.
func (s *Store) AllXMLMappers() []*model.XMLMapper {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.XMLMapper, 0, len(s.xmlMappers))
	for _, xm := range s.xmlMappers {
		if xm != nil && xm.IsMapper {
			out = append(out, xm)
		}
	}
	slices.SortFunc(out, func(a, b *model.XMLMapper) int {
		return strings.Compare(a.FilePath, b.FilePath)
	})
	return out
}

// ResolveEntityForMapper resolves the primary entity class associated with a Mapper or IService interface.
// It inspects BaseMapper<Entity> / IService<Entity> / ServiceImpl<M, Entity>, then falls back to
// associated XML <resultMap type="..."> or Mapper method return/parameter types.
func (s *Store) ResolveEntityForMapper(mapper *model.JavaType) *model.JavaType {
	if mapper == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	resolveName := func(fqn, simple string) *model.JavaType {
		if fqn != "" {
			if jt, ok := s.typesByFQN[fqn]; ok {
				return jt
			}
		}
		if simple != "" {
			if jt, _, ok := s.resolveTypeOrAliasLocked(simple); ok && jt != nil {
				return jt
			}
		}
		return nil
	}

	if jt := resolveName(mapper.EntityTypeFQN, mapper.EntityType); jt != nil {
		return jt
	}
	// Check XML resultMaps and resultTypes for this namespace.
	for _, xm := range s.xmlByNamespace[mapper.FQN] {
		for _, rm := range xm.ResultMaps {
			if jt, _, ok := s.resolveTypeOrAliasLocked(rm.Type); ok && jt != nil && jt.Kind != "interface" {
				return jt
			}
		}
		for _, st := range xm.Statements {
			if st.ResultType != "" {
				if jt, _, ok := s.resolveTypeOrAliasLocked(st.ResultType); ok && jt != nil && jt.Kind != "interface" {
					return jt
				}
			}
		}
	}
	// Check Mapper method return types.
	for _, m := range mapper.Methods {
		cand := strings.TrimSpace(m.ReturnInnerType)
		if cand == "" {
			cand = strings.TrimSpace(m.ReturnType)
		}
		if cand == "" {
			continue
		}
		fqn := javaparser.ResolveTypeFQN(cand, mapper.Imports, mapper.Package)
		if jt := resolveName(fqn, cand); jt != nil && jt.Kind != "interface" {
			return jt
		}
	}
	// Naming convention fallback: UserMapper -> User / UserEntity / UserDO / UserPO.
	base := mapper.Name
	for _, suffix := range []string{"Mapper", "Dao", "DAO", "Repository", "Service"} {
		if strings.HasSuffix(base, suffix) && len(base) > len(suffix) {
			stem := strings.TrimSuffix(base, suffix)
			for _, candidate := range []string{stem, stem + "Entity", stem + "DO", stem + "PO"} {
				if list := s.typesBySimple[candidate]; len(list) == 1 && list[0].Kind != "interface" {
					return list[0]
				}
			}
			break
		}
	}
	return nil
}

// AllJavaTypes returns all indexed Java/Kotlin classes, records, and interfaces sorted by FQN.
func (s *Store) AllJavaTypes() []*model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.JavaType, 0, len(s.typesByFQN))
	for _, jt := range s.typesByFQN {
		out = append(out, jt)
	}
	slices.SortFunc(out, func(a, b *model.JavaType) int {
		return strings.Compare(a.FQN, b.FQN)
	})
	return out
}

// FindSQLFragment locates a <sql id="..."> fragment referenced by refID from cur.
func (s *Store) FindSQLFragment(cur *model.XMLMapper, refID string) (*model.XMLMapper, *model.XMLSqlFragment) {
	if cur == nil || refID == "" {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, frag := range cur.SQLFragments {
		if frag.ID == refID {
			return cur, frag
		}
	}
	if dot := strings.LastIndexByte(refID, '.'); dot > 0 {
		ns := refID[:dot]
		id := refID[dot+1:]
		for _, xm := range s.xmlByNamespace[ns] {
			for _, frag := range xm.SQLFragments {
				if frag.ID == id {
					return xm, frag
				}
			}
		}
	}
	for _, xm := range s.xmlByNamespace[cur.Namespace] {
		for _, frag := range xm.SQLFragments {
			if frag.ID == refID {
				return xm, frag
			}
		}
	}
	return nil, nil
}

// FindResultMap locates a <resultMap id="..."> referenced by rmID from cur.
func (s *Store) FindResultMap(cur *model.XMLMapper, rmID string) (*model.XMLMapper, *model.XMLResultMap) {
	if cur == nil || rmID == "" {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rm := range cur.ResultMaps {
		if rm.ID == rmID {
			return cur, rm
		}
	}
	if dot := strings.LastIndexByte(rmID, '.'); dot > 0 {
		ns := rmID[:dot]
		id := rmID[dot+1:]
		for _, xm := range s.xmlByNamespace[ns] {
			for _, rm := range xm.ResultMaps {
				if rm.ID == id {
					return xm, rm
				}
			}
		}
	}
	for _, xm := range s.xmlByNamespace[cur.Namespace] {
		for _, rm := range xm.ResultMaps {
			if rm.ID == rmID {
				return xm, rm
			}
		}
	}
	return nil, nil
}

// XMLsForNamespace returns all Mapper XML files matching namespace.
func (s *Store) XMLsForNamespace(namespace string) []*model.XMLMapper {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.xmlByNamespace[namespace]
	out := make([]*model.XMLMapper, len(src))
	copy(out, src)
	return out
}

// StatementsForMethod returns all XML statements matching (namespace, methodName).
type StatementMatch struct {
	XML  *model.XMLMapper
	Stmt *model.XMLStatement
}

func (s *Store) StatementsForMethod(namespace, methodName string) []StatementMatch {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var matches []StatementMatch
	for _, xm := range s.xmlByNamespace[namespace] {
		for _, st := range xm.Statements {
			if st.ID == methodName {
				matches = append(matches, StatementMatch{XML: xm, Stmt: st})
			}
		}
	}
	return matches
}

// MethodForStatement resolves the Java/Kotlin Mapper type and method for an XML statement ID.
func (s *Store) MethodForStatement(namespace, stmtID string) (*model.JavaType, *model.JavaMethod) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	jt := s.typesByFQN[namespace]
	if jt == nil {
		return nil, nil
	}
	for i := range jt.Methods {
		if jt.Methods[i].Name == stmtID {
			return jt, &jt.Methods[i]
		}
	}
	return jt, nil
}

// ResolveTypeOrAlias resolves a MyBatis type name or TypeAlias (e.g. "User", "user", "com.example.User")
// to a parsed JavaType (if it exists in the workspace) and its canonical FQN (including built-ins).
func (s *Store) ResolveTypeOrAlias(name string) (*model.JavaType, string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resolveTypeOrAliasLocked(name)
}

func (s *Store) resolveTypeOrAliasLocked(name string) (*model.JavaType, string, bool) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, "", false
	}
	if jt, ok := s.typesByFQN[n]; ok {
		return jt, jt.FQN, true
	}
	if fqn, ok := s.aliases[strings.ToLower(n)]; ok {
		return s.typesByFQN[fqn], fqn, true
	}
	// Accept standard java.* / javax.* / jakarta.* FQN references even without JDK sources indexed.
	if strings.HasPrefix(n, "java.") || strings.HasPrefix(n, "javax.") || strings.HasPrefix(n, "jakarta.") {
		return nil, n, true
	}
	// Fallback: unique simple name match if workspace has it.
	if list := s.typesBySimple[n]; len(list) == 1 {
		return list[0], list[0].FQN, true
	}
	return nil, "", false
}

// ResolveParamType resolves a JavaParam's type to a parsed JavaType in the workspace, if any.
func (s *Store) ResolveParamType(p model.JavaParam, owner *model.JavaType) *model.JavaType {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p.TypeFQN != "" {
		if jt, ok := s.typesByFQN[p.TypeFQN]; ok {
			return jt
		}
	}
	if owner != nil {
		for _, pkg := range owner.WildcardImports {
			if jt, ok := s.typesByFQN[pkg+"."+p.TypeSimple]; ok {
				return jt
			}
		}
		if owner.Package != "" {
			if jt, ok := s.typesByFQN[owner.Package+"."+p.TypeSimple]; ok {
				return jt
			}
		}
	}
	if list := s.typesBySimple[p.TypeSimple]; len(list) == 1 {
		return list[0]
	}
	return nil
}

// ResolveFieldPath walks a dotted property path (e.g. ["address", "city"]) starting from rootType.
func (s *Store) ResolveFieldPath(rootType *model.JavaType, props []string) (*model.JavaType, *model.JavaField) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur := rootType
	var lastField *model.JavaField
	for _, prop := range props {
		if cur == nil {
			return nil, nil
		}
		var found *model.JavaField
		for i := range cur.Fields {
			if cur.Fields[i].Name == prop {
				found = &cur.Fields[i]
				break
			}
		}
		if found == nil {
			return nil, nil
		}
		lastField = found
		if next, ok := s.typesByFQN[found.TypeFQN]; ok {
			cur = next
		} else if list := s.typesBySimple[found.TypeSimple]; len(list) == 1 {
			cur = list[0]
		} else {
			cur = nil
		}
	}
	return cur, lastField
}

// AllTypeAliases returns sorted (alias -> fqn) entries for completion.
func (s *Store) AllTypeAliases() []AliasEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AliasEntry, 0, len(s.aliases)+len(s.typesByFQN))
	seen := make(map[string]bool)
	for alias, fqn := range s.aliases {
		out = append(out, AliasEntry{Label: alias, FQN: fqn, IsAlias: true})
		seen[alias] = true
	}
	for fqn := range s.typesByFQN {
		if !seen[fqn] {
			out = append(out, AliasEntry{Label: fqn, FQN: fqn})
		}
	}
	slices.SortFunc(out, func(a, b AliasEntry) int {
		return strings.Compare(a.Label, b.Label)
	})
	return out
}

// AliasEntry represents one TypeAlias or FQN candidate.
type AliasEntry struct {
	Label   string
	FQN     string
	IsAlias bool
}

// DefaultXMLPathForMapper computes the project-relative path where a new *Mapper.xml should be created,
// honoring multi-module prefixes (e.g. module-a/src/main/java/... -> module-a/src/main/resources/...)
// and Spring Boot mapper-locations when configured, while enforcing safe relative paths (no '..' or leading '/').
func (s *Store) DefaultXMLPathForMapper(mapper *model.JavaType, defaultXMLDir string) string {
	s.mu.RLock()
	cfg := s.projectCfg
	s.mu.RUnlock()

	if mapper == nil {
		return ""
	}
	const fallbackDir = "src/main/resources/mapper"
	dir := sanitizeSafeRelDir(defaultXMLDir)
	if dir == "" {
		dir = fallbackDir
	}

	// Derive directory from configured mapper-locations (e.g. "classpath*:mapper/*Mapper.xml" -> "src/main/resources/mapper").
	for _, rawLoc := range cfg.MapperLocations {
		if derived := dirFromMapperLocation(rawLoc); derived != "" {
			dir = derived
			break
		}
	}

	// Preserve Maven/Gradle sub-module prefix if the Mapper lives under <module>/src/main/...
	normFile := NormalizePath(mapper.FilePath)
	modulePrefix := ""
	if idx := strings.Index(normFile, "/src/main/"); idx > 0 {
		if safeMod := sanitizeSafeRelDir(normFile[:idx]); safeMod != "" {
			modulePrefix = safeMod
		}
	}

	baseName := strings.TrimSpace(mapper.Name)
	if baseName == "" || strings.ContainsAny(baseName, `/\:*?"<>|`) || strings.Contains(baseName, "..") {
		return ""
	}
	fileName := baseName + ".xml"
	if modulePrefix != "" && !strings.HasPrefix(dir, modulePrefix+"/") {
		return path.Join(modulePrefix, dir, fileName)
	}
	return path.Join(dir, fileName)
}

func dirFromMapperLocation(raw string) string {
	loc := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	isFileScheme := false
	switch {
	case strings.HasPrefix(loc, "classpath*:"):
		loc = strings.TrimPrefix(loc, "classpath*:")
	case strings.HasPrefix(loc, "classpath:"):
		loc = strings.TrimPrefix(loc, "classpath:")
	case strings.HasPrefix(loc, "file:"):
		isFileScheme = true
		loc = strings.TrimPrefix(loc, "file:")
	}
	if isFileScheme {
		// Reject absolute filesystem paths like file:/etc/... or file:///C:/...
		if strings.HasPrefix(loc, "/") || hasDrivePrefix(loc) {
			return ""
		}
	} else {
		loc = strings.TrimPrefix(loc, "/")
	}
	if wild := strings.IndexAny(loc, "*?"); wild >= 0 {
		prefix := loc[:wild]
		if strings.HasSuffix(prefix, "/") {
			loc = strings.TrimSuffix(prefix, "/")
		} else {
			// Take parent directory so "mapper/User*Mapper.xml" yields "mapper", not "mapper/User".
			loc = path.Dir(prefix)
		}
	} else {
		loc = path.Dir(loc)
	}
	if loc == "." || loc == "/" {
		loc = ""
	}
	safe := sanitizeSafeRelDir(loc)
	if safe == "" {
		return ""
	}
	if isFileScheme {
		return safe
	}
	return path.Join("src/main/resources", safe)
}

func sanitizeSafeRelDir(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if s == "" || strings.HasPrefix(s, "/") || hasDrivePrefix(s) || strings.ContainsRune(s, '\x00') {
		return ""
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return ""
		}
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func hasDrivePrefix(s string) bool {
	return len(s) >= 2 && s[1] == ':'
}

// NormalizePath converts both Windows and POSIX path separators to forward slashes and cleans leading "./".
func NormalizePath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	p = filepath.ToSlash(p)
	p = strings.TrimPrefix(p, "./")
	if p == "" || p == "." {
		return ""
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func matchesPackagePattern(pkg, pattern string) bool {
	pkg = strings.TrimSpace(pkg)
	pattern = strings.TrimSpace(pattern)
	if pkg == "" || pattern == "" {
		return false
	}
	if pkg == pattern || strings.HasPrefix(pkg, pattern+".") {
		return true
	}
	// Handle Spring wildcard package patterns like "com.example.*.entity" or "com.example.**.domain"
	if strings.ContainsRune(pattern, '*') {
		patParts := strings.Split(pattern, ".")
		pkgParts := strings.Split(pkg, ".")
		return matchPkgParts(patParts, pkgParts)
	}
	return false
}

func matchPkgParts(pat, pkg []string) bool {
	if len(pat) == 0 {
		return true
	}
	if pat[0] == "**" {
		for i := 0; i <= len(pkg); i++ {
			if matchPkgParts(pat[1:], pkg[i:]) {
				return true
			}
		}
		return false
	}
	if len(pkg) == 0 {
		return false
	}
	if pat[0] == "*" || pat[0] == pkg[0] {
		return matchPkgParts(pat[1:], pkg[1:])
	}
	return false
}
