package config

// ValueKind describes the expected value domain of a lombok.config key.
type ValueKind string

const (
	KindBool           ValueKind = "bool"
	KindFlagUsage      ValueKind = "flag_usage"
	KindCallSuper      ValueKind = "call_super"
	KindIdentifier     ValueKind = "identifier"
	KindString         ValueKind = "string"
	KindStringList     ValueKind = "string_list"
	KindCapitalization ValueKind = "capitalization"
	KindNullness       ValueKind = "nullness"
	KindExceptionType  ValueKind = "exception_type"
)

// KeySpec documents one known lombok.config key.
type KeySpec struct {
	Key           string
	Kind          ValueKind
	Default       string
	AllowedValues []string
	IsList        bool
	Description   string
}

var flagUsageValues = []string{"warning", "error", "allow"}
var callSuperValues = []string{"call", "skip", "warn"}
var boolValues = []string{"true", "false"}
var capitalizationValues = []string{"basic", "beanspec"}
var exceptionTypeValues = []string{"NullPointerException", "IllegalArgumentException", "JDK", "Guava", "Assertion"}
var nullnessValues = []string{
	"none", "javax", "eclipse", "jetbrains", "netbeans", "androidx",
	"android.support", "checkerframework", "findbugs", "spring", "jml", "jspecify",
}

// KnownKeys lists standard Project Lombok configuration keys in deterministic alphabetical order.
var KnownKeys = []KeySpec{
	{
		Key:           "config.stopBubbling",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Tell Lombok that this directory is a root and it should stop searching parent directories for additional `lombok.config` files.",
	},
	{
		Key:           "lombok.accessors.capitalization",
		Kind:          KindCapitalization,
		Default:       "basic",
		AllowedValues: capitalizationValues,
		Description:   "Controls how Lombok capitalizes field names for getters and setters (`basic`: `uName` -> `getUName`, `beanspec`: `uName` -> `getuName`).",
	},
	{
		Key:           "lombok.accessors.chain",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, generated setters return `this` instead of `void` to support fluent method chaining.",
	},
	{
		Key:           "lombok.accessors.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Accessors` is used.",
	},
	{
		Key:           "lombok.accessors.fluent",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, generated getters and setters omit the `get`/`is`/`set` prefix (e.g. `name()` and `name(String)`).",
	},
	{
		Key:           "lombok.accessors.makeFinal",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, generated getters, setters, and `with` methods are marked `final`.",
	},
	{
		Key:         "lombok.accessors.prefix",
		Kind:        KindStringList,
		Default:     "(empty)",
		IsList:      true,
		Description: "List of field name prefixes (such as `m_` or `f`) to strip when generating getter and setter names. Use `+=` to add entries.",
	},
	{
		Key:           "lombok.addGeneratedAnnotation",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate `@javax.annotation.Generated(\"lombok\")` on all Lombok-generated methods and constructors (deprecated in favor of `lombok.addLombokGeneratedAnnotation`).",
	},
	{
		Key:           "lombok.addJavaxGeneratedAnnotation",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate `@javax.annotation.Generated(\"lombok\")` on all Lombok-generated elements.",
	},
	{
		Key:           "lombok.addLombokGeneratedAnnotation",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate `@lombok.Generated` on all Lombok-generated methods, constructors, and inner classes so coverage tools (such as JaCoCo) can ignore boilerplate.",
	},
	{
		Key:           "lombok.addNullAnnotations",
		Kind:          KindNullness,
		Default:       "none",
		AllowedValues: nullnessValues,
		Description:   "Generate nullability annotations (`@NonNull` / `@Nullable`) from the chosen library on Lombok-generated methods and parameters.",
	},
	{
		Key:           "lombok.addSuppressWarnings",
		Kind:          KindBool,
		Default:       "true",
		AllowedValues: boolValues,
		Description:   "Emit `@SuppressWarnings(\"all\")` on Lombok-generated code.",
	},
	{
		Key:           "lombok.allArgsConstructor.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@AllArgsConstructor` is used.",
	},
	{
		Key:           "lombok.anyConstructor.addConstructorProperties",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate `@java.beans.ConstructorProperties` on Lombok-generated constructors.",
	},
	{
		Key:           "lombok.anyConstructor.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever any Lombok constructor annotation is used.",
	},
	{
		Key:           "lombok.anyConstructor.suppressConstructorProperties",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Suppress generating `@java.beans.ConstructorProperties` (legacy compatibility option).",
	},
	{
		Key:         "lombok.builder.className",
		Kind:        KindString,
		Default:     "*Builder",
		Description: "Default naming template for `@Builder` inner classes; `*` is replaced by the target class name.",
	},
	{
		Key:           "lombok.builder.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Builder` is used.",
	},
	{
		Key:           "lombok.cleanup.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Cleanup` is used.",
	},
	{
		Key:         "lombok.copyableAnnotations",
		Kind:        KindStringList,
		Default:     "(empty)",
		IsList:      true,
		Description: "List of fully qualified annotation names that Lombok should copy from fields to generated getters, setters, and constructor parameters.",
	},
	{
		Key:           "lombok.data.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Data` is used.",
	},
	{
		Key:           "lombok.equalsAndHashCode.callSuper",
		Kind:          KindCallSuper,
		Default:       "warn",
		AllowedValues: callSuperValues,
		Description:   "Controls whether `@EqualsAndHashCode` calls `super.equals` / `super.hashCode` when extending a class (`call`, `skip`, or `warn`).",
	},
	{
		Key:           "lombok.equalsAndHashCode.doNotUseGetters",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, `@EqualsAndHashCode` accesses fields directly instead of calling getters.",
	},
	{
		Key:           "lombok.equalsAndHashCode.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@EqualsAndHashCode` is used.",
	},
	{
		Key:           "lombok.fieldDefaults.defaultFinal",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, marks all fields `final` by default unless annotated with `@NonFinal`.",
	},
	{
		Key:           "lombok.fieldDefaults.defaultPrivate",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, marks all package-private fields `private` by default unless annotated with `@PackagePrivate`.",
	},
	{
		Key:           "lombok.fieldDefaults.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@FieldDefaults` is used.",
	},
	{
		Key:           "lombok.getter.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Getter` is used.",
	},
	{
		Key:           "lombok.getter.lazy.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Getter(lazy = true)` is used.",
	},
	{
		Key:           "lombok.getter.noIsPrefix",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, primitive `boolean` getters use `getFoo()` instead of `isFoo()`.",
	},
	{
		Key:         "lombok.log.custom.declaration",
		Kind:        KindString,
		Default:     "(none)",
		Description: "Custom logger factory declaration used by `@CustomLog` (e.g. `com.acme.Logger com.acme.LoggerFactory.get(TYPE)`).",
	},
	{
		Key:           "lombok.log.fieldIsStatic",
		Kind:          KindBool,
		Default:       "true",
		AllowedValues: boolValues,
		Description:   "Controls whether Lombok logger fields (`@Slf4j`, `@Log4j2`, `@Log`, etc.) are declared `static`.",
	},
	{
		Key:         "lombok.log.fieldName",
		Kind:        KindIdentifier,
		Default:     "log",
		Description: "Field name generated by Lombok logging annotations such as `@Slf4j`, `@Log4j2`, and `@Log`.",
	},
	{
		Key:           "lombok.log.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever any Lombok logging annotation is used.",
	},
	{
		Key:           "lombok.log.javaUtilLogging.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Log` (`java.util.logging`) is used.",
	},
	{
		Key:           "lombok.log.log4j2.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Log4j2` is used.",
	},
	{
		Key:           "lombok.log.slf4j.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Slf4j` is used.",
	},
	{
		Key:           "lombok.noArgsConstructor.extraPrivate",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate an extra private no-args constructor when `@Data`, `@Value`, or `@AllArgsConstructor` is used.",
	},
	{
		Key:           "lombok.noArgsConstructor.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@NoArgsConstructor` is used.",
	},
	{
		Key:           "lombok.nonNull.exceptionType",
		Kind:          KindExceptionType,
		Default:       "NullPointerException",
		AllowedValues: exceptionTypeValues,
		Description:   "Exception type thrown by `@NonNull` null checks (`NullPointerException`, `IllegalArgumentException`, `JDK`, `Guava`, `Assertion`).",
	},
	{
		Key:           "lombok.nonNull.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@NonNull` is used.",
	},
	{
		Key:           "lombok.requiredArgsConstructor.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@RequiredArgsConstructor` is used.",
	},
	{
		Key:           "lombok.setter.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Setter` is used.",
	},
	{
		Key:           "lombok.singular.auto",
		Kind:          KindBool,
		Default:       "true",
		AllowedValues: boolValues,
		Description:   "Automatically singularize English plural collection field names annotated with `@Singular`.",
	},
	{
		Key:           "lombok.singular.useGuava",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "Generate Guava immutable collections instead of `java.util.Collections` wrappers for `@Singular` fields.",
	},
	{
		Key:           "lombok.sneakyThrows.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@SneakyThrows` is used.",
	},
	{
		Key:           "lombok.superBuilder.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@SuperBuilder` is used.",
	},
	{
		Key:           "lombok.synchronized.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Synchronized` is used.",
	},
	{
		Key:           "lombok.toString.callSuper",
		Kind:          KindCallSuper,
		Default:       "skip",
		AllowedValues: callSuperValues,
		Description:   "Controls whether `@ToString` includes `super.toString()` (`call`, `skip`, or `warn`).",
	},
	{
		Key:           "lombok.toString.doNotUseGetters",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, `@ToString` accesses fields directly instead of calling getters.",
	},
	{
		Key:           "lombok.toString.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@ToString` is used.",
	},
	{
		Key:           "lombok.toString.includeFieldNames",
		Kind:          KindBool,
		Default:       "true",
		AllowedValues: boolValues,
		Description:   "Include field names in generated `toString()` output (`User(id=1, name=Ada)` vs `User(1, Ada)`).",
	},
	{
		Key:           "lombok.toString.onlyExplicitlyIncluded",
		Kind:          KindBool,
		Default:       "false",
		AllowedValues: boolValues,
		Description:   "When `true`, `@ToString` only includes fields and methods annotated with `@ToString.Include`.",
	},
	{
		Key:           "lombok.val.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `val` is used.",
	},
	{
		Key:           "lombok.value.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@Value` is used.",
	},
	{
		Key:           "lombok.var.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `var` is used.",
	},
	{
		Key:           "lombok.with.flagUsage",
		Kind:          KindFlagUsage,
		Default:       "allow",
		AllowedValues: flagUsageValues,
		Description:   "Emit a warning or error whenever `@With` is used.",
	},
}

var knownKeysByLower map[string]KeySpec

func init() {
	knownKeysByLower = make(map[string]KeySpec, len(KnownKeys))
	for _, spec := range KnownKeys {
		knownKeysByLower[toLowerASCII(spec.Key)] = spec
	}
}

// LookupKey looks up a lombok.config key case-insensitively (matching Lombok's own rules).
func LookupKey(key string) (KeySpec, bool) {
	spec, ok := knownKeysByLower[toLowerASCII(key)]
	return spec, ok
}

func toLowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
