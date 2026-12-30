package hover

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

// Provide returns Markdown hover documentation for lombok.config keys or Java Lombok annotations.
func Provide(req pluginapi.HoverProviderRequest, eff config.EffectiveConfig, enableConfig bool) pluginapi.HoverProviderResponse {
	if config.IsConfigFile(req.Path) {
		if !enableConfig {
			return pluginapi.HoverProviderResponse{}
		}
		return config.Hover(req, &eff)
	}
	if req.LanguageID != "java" && !strings.HasSuffix(strings.ToLower(req.Path), ".java") {
		return pluginapi.HoverProviderResponse{}
	}
	if req.Text == "" {
		return pluginapi.HoverProviderResponse{}
	}

	jf := javaparse.Parse(req.Path, req.Text)
	off := jf.LineIndex.PosToOffset(req.Line, req.Column)
	cls, field, ann := jf.FindAnnotationAtOffset(off)
	if cls == nil || ann == nil || !javaparse.IsLombokAnnotation(*ann) {
		return pluginapi.HoverProviderResponse{}
	}

	md := buildAnnotationHover(cls, field, *ann, eff)
	if md == "" {
		return pluginapi.HoverProviderResponse{}
	}
	r := jf.LineIndex.SpanToRange(ann.Span)
	return pluginapi.HoverProviderResponse{
		Handled:  true,
		Markdown: md,
		Range:    &r,
	}
}

func buildAnnotationHover(cls *model.ClassDecl, field *model.FieldDecl, ann model.Annotation, eff config.EffectiveConfig) string {
	var sb strings.Builder
	fqn := ann.FQN
	if fqn == "" {
		fqn = javaparse.LombokFQNForSimpleName(ann.SimpleName)
	}
	sb.WriteString(fmt.Sprintf("### `@%s`", ann.SimpleName))
	if fqn != "" {
		sb.WriteString(fmt.Sprintf(" (`%s`)", fqn))
	}
	sb.WriteString("\n\n")

	switch ann.SimpleName {
	case "Data":
		sb.WriteString(fmt.Sprintf("Generates getters for all non-static fields, setters for all non-final fields, `toString()`, `equals()`/`hashCode()`, and a required-args constructor for **`%s`**.\n", cls.Name))
	case "Value":
		sb.WriteString(fmt.Sprintf("Immutable variant of `@Data`: makes **`%s`** and its fields `private final`, and generates getters, an all-args constructor, `toString()`, and `equals()`/`hashCode()`.\n", cls.Name))
	case "Getter":
		if field != nil {
			sb.WriteString(fmt.Sprintf("Generates a getter method for field **`%s`** (`%s`).\n", field.Name, field.Type))
		} else {
			sb.WriteString(fmt.Sprintf("Generates getter methods for all eligible non-static fields in **`%s`**.\n", cls.Name))
		}
	case "Setter":
		if field != nil {
			sb.WriteString(fmt.Sprintf("Generates a setter method for field **`%s`** (`%s`).\n", field.Name, field.Type))
		} else {
			sb.WriteString(fmt.Sprintf("Generates setter methods for all eligible non-static, non-final fields in **`%s`**.\n", cls.Name))
		}
		if eff.AccessorsChain {
			sb.WriteString("\n- **Effective `lombok.config`**: `lombok.accessors.chain = true` (setters return `this`).\n")
		}
	case "Builder":
		builderName := strings.ReplaceAll(eff.BuilderClassName, "*", cls.Name)
		sb.WriteString(fmt.Sprintf("Generates a fluent builder API (`%s.builder()` and static inner class `%s`) for **`%s`**.\n", cls.Name, builderName, cls.Name))
	case "Builder.Default":
		sb.WriteString("Preserves the field's initializer expression as the default value when constructing instances through `@Builder`.\n")
	case "NoArgsConstructor":
		sb.WriteString(fmt.Sprintf("Generates a no-argument constructor `%s()`.\n", cls.Name))
	case "AllArgsConstructor":
		sb.WriteString(fmt.Sprintf("Generates a constructor accepting all non-static, non-initialized-final fields of **`%s`**.\n", cls.Name))
	case "RequiredArgsConstructor":
		sb.WriteString(fmt.Sprintf("Generates a constructor accepting all uninitialized `final` and `@NonNull` fields of **`%s`**.\n", cls.Name))
	case "ToString":
		sb.WriteString(fmt.Sprintf("Generates `toString()` for **`%s`**.\n", cls.Name))
	case "EqualsAndHashCode":
		sb.WriteString(fmt.Sprintf("Generates `equals(Object)` and `hashCode()` for **`%s`**.\n", cls.Name))
	case "Slf4j":
		sb.WriteString(fmt.Sprintf("Generates SLF4J logger field `%s` (`org.slf4j.Logger`) in **`%s`**.\n", eff.LogFieldName, cls.Name))
	case "Log4j2":
		sb.WriteString(fmt.Sprintf("Generates Log4j2 logger field `%s` (`org.apache.logging.log4j.Logger`) in **`%s`**.\n", eff.LogFieldName, cls.Name))
	case "Log":
		sb.WriteString(fmt.Sprintf("Generates `java.util.logging.Logger` field `%s` in **`%s`**.\n", eff.LogFieldName, cls.Name))
	default:
		sb.WriteString("Project Lombok compile-time annotation.\n")
	}

	if len(eff.Sources) > 0 {
		sb.WriteString(fmt.Sprintf("\n*Active `lombok.config`: `%s`*", strings.Join(eff.Sources, "`, `")))
	}
	return sb.String()
}
