package index

import (
	"encoding/json"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"unsafe"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

type synthWorkspaceCaller struct {
	files   []string
	sources map[string]string
}

func (c *synthWorkspaceCaller) InvokeHost(_, method string, payload []byte, _ pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	switch method {
	case pluginapi.MethodWorkspaceFindFiles:
		out, err := json.Marshal(pluginapi.WorkspaceFindFilesResponse{Files: c.files})
		return 1, out, err
	case pluginapi.MethodWorkspaceReadFile:
		var req pluginapi.WorkspaceReadFileRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return 0, nil, err
		}
		txt, ok := c.sources[req.Path]
		if !ok {
			return 0, nil, fmt.Errorf("not found: %s", req.Path)
		}
		out, err := json.Marshal(pluginapi.WorkspaceReadFileResponse{Path: req.Path, Text: txt})
		return 1, out, err
	default:
		return 1, []byte(`{}`), nil
	}
}

func stringAliasesBuffer(s, buf string) bool {
	if len(s) == 0 || len(buf) == 0 {
		return false
	}
	sp := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	bp := uintptr(unsafe.Pointer(unsafe.StringData(buf)))
	return sp >= bp && sp < bp+uintptr(len(buf))
}

func TestColdStartMemoryRetentionBudgetAndReset(t *testing.T) {
	const (
		numEntities = 900
		numMappers  = 100
	)

	// Build ~16 KB synthetic padding per file (~18 MB raw source across 1,100 files).
	javaPadding := strings.Repeat("        // synthetic comment padding line for memory retention verification\n", 200)
	xmlPadding := strings.Repeat("        <!-- synthetic xml comment padding line for memory retention verification -->\n", 80)

	files := make([]string, 0, numEntities+numMappers*2)
	sources := make(map[string]string, numEntities+numMappers*2)

	for i := 0; i < numEntities; i++ {
		rel := fmt.Sprintf("src/main/java/com/example/synth/entity/Item%04d.java", i)
		src := fmt.Sprintf(`package com.example.synth.entity;

import java.math.BigDecimal;
import java.time.LocalDateTime;
import com.baomidou.mybatisplus.annotation.TableField;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;

@TableName("t_item_%04d")
public class Item%04d {
    @TableId("id")
    private Long id;
    @TableField("item_name")
    private String itemName;
    private BigDecimal amount;
    private LocalDateTime createdAt;

    public String describe() {
%s
        return itemName;
    }
}
`, i, i, javaPadding)
		files = append(files, rel)
		sources[rel] = src
	}

	for i := 0; i < numMappers; i++ {
		mRel := fmt.Sprintf("src/main/java/com/example/synth/mapper/Item%04dMapper.java", i)
		mSrc := fmt.Sprintf(`package com.example.synth.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.synth.entity.Item%04d;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import java.util.List;

@Mapper
public interface Item%04dMapper extends BaseMapper<Item%04d> {
    List<Item%04d> findByName(@Param("name") String name);
}
/*
%s
*/
`, i, i, i, i, javaPadding)
		files = append(files, mRel)
		sources[mRel] = mSrc

		xRel := fmt.Sprintf("src/main/resources/mapper/Item%04dMapper.xml", i)
		xSrc := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<mapper namespace="com.example.synth.mapper.Item%04dMapper">
    <resultMap id="BaseMap" type="com.example.synth.entity.Item%04d">
        <id column="id" property="id"/>
        <result column="item_name" property="itemName"/>
    </resultMap>
    <sql id="Cols">id, item_name, amount</sql>
    <select id="findByName" resultMap="BaseMap">
        SELECT <include refid="Cols"/>
        FROM t_item_%04d
        <where>
            <if test="name != null and name != ''">
                AND item_name = #{name, jdbcType=VARCHAR}
            </if>
        </where>
%s
    </select>
</mapper>
`, i, i, i, xmlPadding)
		files = append(files, xRel)
		sources[xRel] = xSrc
	}

	// Capture baseline HeapAlloc before ColdStart.
	runtime.GC()
	runtime.GC()
	var msBefore runtime.MemStats
	runtime.ReadMemStats(&msBefore)

	store := NewStore()
	store.Reset("/workspace/synth", true)
	caller := &synthWorkspaceCaller{files: files, sources: sources}
	if err := store.ColdStart(pluginapi.NewClient(caller)); err != nil {
		t.Fatalf("ColdStart failed: %v", err)
	}

	// Drop the fixture map so only the indexed Store retains memory.
	// Keep one sample entity and one sample XML string solely to verify zero substring aliasing.
	sampleEntityPath := "src/main/java/com/example/synth/entity/Item0000.java"
	sampleXMLPath := "src/main/resources/mapper/Item0000Mapper.xml"
	sampleEntityBuf := sources[sampleEntityPath]
	sampleXMLBuf := sources[sampleXMLPath]
	caller.sources = nil
	sources = nil

	// 1. Verify full indexing fidelity.
	mappers, xmls := store.Stats()
	if mappers != numMappers || xmls != numMappers {
		t.Fatalf("Stats() = (%d, %d), want (%d, %d)", mappers, xmls, numMappers, numMappers)
	}
	if got := len(store.AllJavaTypes()); got != numEntities+numMappers {
		t.Fatalf("AllJavaTypes() = %d, want %d", got, numEntities+numMappers)
	}
	mapper0 := store.MapperByFQN("com.example.synth.mapper.Item0000Mapper")
	if mapper0 == nil {
		t.Fatal("expected Item0000Mapper to be indexed")
	}
	if ent0 := store.ResolveEntityForMapper(mapper0); ent0 == nil || ent0.FQN != "com.example.synth.entity.Item0000" {
		t.Fatalf("ResolveEntityForMapper = %+v, want Item0000", ent0)
	}
	if matches := store.StatementsForMethod(mapper0.FQN, "findByName"); len(matches) != 1 {
		t.Fatalf("StatementsForMethod = %d, want 1", len(matches))
	}

	// 2. Verify non-interface pruning and compact XML index retention.
	jfEnt := store.JavaFile(sampleEntityPath)
	if jfEnt == nil || len(jfEnt.Types) != 1 {
		t.Fatalf("expected indexed entity file, got %+v", jfEnt)
	}
	entType := jfEnt.Types[0]
	if len(entType.Methods) != 0 || len(entType.Annotations) != 0 || len(entType.Supertypes) != 0 ||
		jfEnt.Imports != nil || jfEnt.WildcardImports != nil || entType.Imports != nil {
		t.Fatalf("non-interface class retained pruned metadata: methods=%d anns=%d supers=%d imports=%d",
			len(entType.Methods), len(entType.Annotations), len(entType.Supertypes), len(jfEnt.Imports))
	}
	if len(entType.Fields) != 4 || entType.Fields[1].ColumnName != "item_name" || len(entType.Fields[1].Annotations) != 0 {
		t.Fatalf("entity field metadata corrupted or unpruned: %+v", entType.Fields)
	}

	xm0 := store.XMLMapper(sampleXMLPath)
	if xm0 == nil || len(xm0.Statements) != 1 {
		t.Fatalf("expected indexed XML mapper, got %+v", xm0)
	}
	st0 := xm0.Statements[0]
	if len(st0.Placeholders) != 0 || len(st0.ForeachBlocks) != 0 || len(st0.BindVars) != 0 {
		t.Fatalf("indexed XML statement retained unpruned cursor details: ph=%d fe=%d bind=%d",
			len(st0.Placeholders), len(st0.ForeachBlocks), len(st0.BindVars))
	}
	if !xm0.HasCloseTag || !xm0.EndsWithNewline || len(st0.OgnlTests) != 1 || !strings.Contains(st0.PreviewSnippet, "SELECT") {
		t.Fatalf("indexed XML metadata missing: close=%v nl=%v ognl=%d snippet=%q",
			xm0.HasCloseTag, xm0.EndsWithNewline, len(st0.OgnlTests), st0.PreviewSnippet)
	}

	// 3. Verify zero substring aliasing against padded source buffers (also test UpdateFile direct path).
	store.UpdateFile(sampleXMLPath, sampleXMLBuf)
	xmUpdated := store.XMLMapper(sampleXMLPath)
	for _, s := range []string{
		xmUpdated.FilePath, xmUpdated.Namespace,
		xmUpdated.Statements[0].ID, xmUpdated.Statements[0].ResultMap,
		xmUpdated.Statements[0].OgnlTests[0].Expr, xmUpdated.Statements[0].PreviewSnippet,
		xmUpdated.SQLFragments[0].ID, xmUpdated.SQLFragments[0].PreviewSnippet,
	} {
		if stringAliasesBuffer(s, sampleXMLBuf) {
			t.Fatalf("retained XML string %q aliases raw source buffer", s)
		}
	}
	store.UpdateFile(sampleEntityPath, sampleEntityBuf)
	jfUpdated := store.JavaFile(sampleEntityPath)
	for _, s := range []string{
		jfUpdated.FilePath, jfUpdated.Package,
		jfUpdated.Types[0].Name, jfUpdated.Types[0].FQN, jfUpdated.Types[0].TableName,
		jfUpdated.Types[0].Fields[1].Name, jfUpdated.Types[0].Fields[1].ColumnName,
	} {
		if stringAliasesBuffer(s, sampleEntityBuf) {
			t.Fatalf("retained Java string %q aliases raw source buffer", s)
		}
	}

	// 4. Verify retained HeapAlloc stays well below 25 MB for 1,100 padded files (~18 MB raw source).
	sampleEntityBuf = ""
	sampleXMLBuf = ""
	runtime.GC()
	runtime.GC()
	debug.FreeOSMemory()
	var msIndexed runtime.MemStats
	runtime.ReadMemStats(&msIndexed)

	const maxRetainedBytes = 25 << 20 // 25 MiB strict budget
	var retained uint64
	if msIndexed.HeapAlloc > msBefore.HeapAlloc {
		retained = msIndexed.HeapAlloc - msBefore.HeapAlloc
	}
	if retained > maxRetainedBytes {
		t.Fatalf("retained HeapAlloc delta = %.2f MiB (before=%.2f MiB, after=%.2f MiB), exceeds budget %.2f MiB",
			float64(retained)/(1024*1024),
			float64(msBefore.HeapAlloc)/(1024*1024),
			float64(msIndexed.HeapAlloc)/(1024*1024),
			float64(maxRetainedBytes)/(1024*1024))
	}

	// 5. Verify Reset() releases retained index structures cleanly.
	store.Reset("", false)
	if m, x := store.Stats(); m != 0 || x != 0 {
		t.Fatalf("after Reset Stats() = (%d, %d), want (0, 0)", m, x)
	}
	if got := len(store.AllJavaTypes()); got != 0 {
		t.Fatalf("after Reset AllJavaTypes() = %d, want 0", got)
	}
	if got := len(store.AllXMLMappers()); got != 0 {
		t.Fatalf("after Reset AllXMLMappers() = %d, want 0", got)
	}

	runtime.GC()
	runtime.GC()
	var msReset runtime.MemStats
	runtime.ReadMemStats(&msReset)
	// After Reset, heap delta above pre-ColdStart baseline should shrink below 12 MiB
	// (accounting for one-time static gotreesitter Java grammar tables).
	const maxPostResetDelta = 12 << 20
	var postResetDelta uint64
	if msReset.HeapAlloc > msBefore.HeapAlloc {
		postResetDelta = msReset.HeapAlloc - msBefore.HeapAlloc
	}
	if postResetDelta > maxPostResetDelta {
		t.Fatalf("post-Reset HeapAlloc delta = %.2f MiB (before=%.2f MiB, reset=%.2f MiB), exceeds %.2f MiB",
			float64(postResetDelta)/(1024*1024),
			float64(msBefore.HeapAlloc)/(1024*1024),
			float64(msReset.HeapAlloc)/(1024*1024),
			float64(maxPostResetDelta)/(1024*1024))
	}
	runtime.KeepAlive(store)
}

func TestReadFileTextRejectsUnsafePaths(t *testing.T) {
	store := NewStore()
	called := 0
	store.SetFileReader(func(relPath string) (string, bool) {
		called++
		return "ok:" + relPath, true
	})

	for _, bad := range []string{
		"",
		"   ",
		".",
		"/etc/passwd",
		"../secret.xml",
		"src/../../secret.xml",
		"src/symlink/../secret.xml",
		"src/dir/../other.xml",
		"..",
		`C:\Windows\System32\drivers\etc\hosts`,
		"C:/Workspace/secret.xml",
		"c:secret.xml",
		`\\server\share\a.xml`,
		"//server/share/a.xml",
		"src/main/resources/a\x00.xml",
	} {
		if _, ok := store.ReadFileText(bad); ok {
			t.Fatalf("expected ReadFileText(%q) to fail", bad)
		}
	}
	if called != 0 {
		t.Fatalf("fileReader was invoked %d times for unsafe paths", called)
	}

	got, ok := store.ReadFileText("src/main/resources/mapper/UserMapper.xml")
	if !ok || got != "ok:src/main/resources/mapper/UserMapper.xml" || called != 1 {
		t.Fatalf("expected safe relative path to succeed, got (%q, %v), called=%d", got, ok, called)
	}
}
