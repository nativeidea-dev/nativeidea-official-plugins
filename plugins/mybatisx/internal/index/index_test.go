package index

import (
	"encoding/json"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

func TestNormalizePathAndIgnoredDirs(t *testing.T) {
	if got := NormalizePath(`module-a\src\main\java\UserMapper.java`); got != "module-a/src/main/java/UserMapper.java" {
		t.Fatalf("NormalizePath windows path = %q", got)
	}
	if got := NormalizePath("./src/main/resources/mapper/UserMapper.xml"); got != "src/main/resources/mapper/UserMapper.xml" {
		t.Fatalf("NormalizePath leading ./ = %q", got)
	}

	store := NewStore()
	xmlSrc := `<mapper namespace="com.example.UserMapper"><select id="find">SELECT 1</select></mapper>`
	store.UpdateFile("module-a/target/classes/mapper/UserMapper.xml", xmlSrc)
	store.UpdateFile("build/resources/main/mapper/UserMapper.xml", xmlSrc)
	if len(store.XMLsForNamespace("com.example.UserMapper")) != 0 {
		t.Fatalf("target/ and build/ files must not be indexed")
	}
}

func TestDefaultXMLPathForMapperSafetyAndWildcards(t *testing.T) {
	mapper := &model.JavaType{
		Name:     "UserMapper",
		FQN:      "com.example.mapper.UserMapper",
		FilePath: "module-a/src/main/java/com/example/mapper/UserMapper.java",
	}

	// 1. Traversal / absolute defaultXMLDir falls back safely.
	store := NewStore()
	if got := store.DefaultXMLPathForMapper(mapper, "../../etc/passwd"); got != "module-a/src/main/resources/mapper/UserMapper.xml" {
		t.Fatalf("traversal defaultXMLDir got %q", got)
	}
	if got := store.DefaultXMLPathForMapper(mapper, "/abs/mapper"); got != "module-a/src/main/resources/mapper/UserMapper.xml" {
		t.Fatalf("absolute defaultXMLDir got %q", got)
	}

	// 2. Wildcard in filename (mapper/User*Mapper.xml) takes parent directory "mapper", not "mapper/User".
	store.UpdateFile("module-a/src/main/resources/application.yml", "mybatis:\n  mapper-locations: classpath*:mapper/User*Mapper.xml\n")
	if got := store.DefaultXMLPathForMapper(mapper, "src/main/resources/xml"); got != "module-a/src/main/resources/mapper/UserMapper.xml" {
		t.Fatalf("wildcard filename mapper-locations got %q", got)
	}

	// 3. Relative file: prefix is preserved cleanly; absolute file:/etc/... is rejected.
	store.UpdateFile("module-a/src/main/resources/application.yml", "mybatis:\n  mapper-locations: file:sql-mappers/*.xml\n")
	if got := store.DefaultXMLPathForMapper(mapper, "src/main/resources/mapper"); got != "module-a/sql-mappers/UserMapper.xml" {
		t.Fatalf("relative file: mapper-locations got %q", got)
	}
	store.UpdateFile("module-a/src/main/resources/application.yml", "mybatis:\n  mapper-locations: file:/etc/evil/*.xml\n")
	if got := store.DefaultXMLPathForMapper(mapper, "src/main/resources/mapper"); got != "module-a/src/main/resources/mapper/UserMapper.xml" {
		t.Fatalf("absolute file: mapper-locations should fall back, got %q", got)
	}
}

type hookCaller struct {
	onRead func(path string) (string, error)
	files  []string
}

func (c *hookCaller) InvokeHost(service, method string, payload []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	switch method {
	case pluginapi.MethodWorkspaceFindFiles:
		out, _ := json.Marshal(pluginapi.WorkspaceFindFilesResponse{Files: c.files})
		return 1, out, nil
	case pluginapi.MethodWorkspaceReadFile:
		var req pluginapi.WorkspaceReadFileRequest
		_ = json.Unmarshal(payload, &req)
		txt, err := c.onRead(req.Path)
		if err != nil {
			return 1, nil, err
		}
		out, _ := json.Marshal(pluginapi.WorkspaceReadFileResponse{Path: req.Path, Text: txt})
		return 1, out, nil
	}
	return 1, nil, nil
}

func TestColdStartGenerationGuardAndDirtyPreservation(t *testing.T) {
	// Case A: Live UpdateFile during ColdStart must NOT be overwritten by stale disk content.
	store := NewStore()
	caller := &hookCaller{
		files: []string{"src/main/resources/mapper/UserMapper.xml"},
		onRead: func(path string) (string, error) {
			// Simulate a concurrent live edit arriving while ColdStart is reading disk.
			store.UpdateFile(path, `<mapper namespace="com.example.UserMapper"><select id="liveEdit">SELECT 2</select></mapper>`)
			return `<mapper namespace="com.example.UserMapper"><select id="staleDisk">SELECT 1</select></mapper>`, nil
		},
	}
	if err := store.ColdStart(pluginapi.NewClient(caller)); err != nil {
		t.Fatalf("ColdStart: %v", err)
	}
	xm := store.XMLMapper("src/main/resources/mapper/UserMapper.xml")
	if xm == nil || len(xm.Statements) != 1 || xm.Statements[0].ID != "liveEdit" {
		t.Fatalf("expected liveEdit to survive ColdStart, got %+v", xm)
	}

	// Case B: Reset during ColdStart discards stale cold-start snapshot completely.
	store2 := NewStore()
	caller2 := &hookCaller{
		files: []string{"src/main/resources/mapper/OldMapper.xml"},
		onRead: func(path string) (string, error) {
			store2.Reset("/new-project", true)
			return `<mapper namespace="com.old.OldMapper"><select id="old">SELECT 1</select></mapper>`, nil
		},
	}
	if err := store2.ColdStart(pluginapi.NewClient(caller2)); err != nil {
		t.Fatalf("ColdStart reset: %v", err)
	}
	if store2.XMLMapper("src/main/resources/mapper/OldMapper.xml") != nil {
		t.Fatalf("stale ColdStart snapshot must be discarded after Reset")
	}
}
