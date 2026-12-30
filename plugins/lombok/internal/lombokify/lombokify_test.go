package lombokify

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
)

func TestLombokifyFullPOJOCollapsesToDataAndSlf4j(t *testing.T) {
	src := `package com.acme;

import java.util.Objects;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

public class Customer {
    private static final Logger log = LoggerFactory.getLogger(Customer.class);
    private final Long id;
    private String name;

    public Customer(Long id) {
        this.id = id;
    }

    public Long getId() {
        return this.id;
    }

    public String getName() {
        return name;
    }

    public void setName(String name) {
        this.name = name;
    }

    @Override
    public String toString() {
        return "Customer(id=" + id + ", name=" + name + ")";
    }

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof Customer)) return false;
        Customer other = (Customer) o;
        return Objects.equals(id, other.id) && Objects.equals(name, other.name);
    }

    @Override
    public int hashCode() {
        return Objects.hash(id, name);
    }
}
`
	res := LombokifyFile(src, Options{Config: config.DefaultEffectiveConfig()})
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"import lombok.Data;",
		"import lombok.extern.slf4j.Slf4j;",
		"@Data",
		"@Slf4j",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}
	for _, absent := range []string{
		"LoggerFactory",
		"import java.util.Objects;",
		"getId()",
		"setName(",
		"toString()",
		"equals(",
		"hashCode()",
		"public Customer(Long id)",
	} {
		if strings.Contains(res.NewText, absent) {
			t.Errorf("boilerplate %q was not removed:\n%s", absent, res.NewText)
		}
	}
}

func TestLombokifyPreservesCustomLogicAndAvoidsDataOnJPAEntity(t *testing.T) {
	src := `package com.acme;

import jakarta.persistence.Entity;
import java.util.Objects;

@Entity
public class Account {
    private Long id;
    private String email;

    public Long getId() {
        return id;
    }

    public void setId(Long id) {
        this.id = id;
    }

    public String getEmail() {
        return email == null ? "" : email.toLowerCase();
    }

    public void setEmail(String email) {
        this.email = email;
    }

    @Override
    public String toString() {
        return "Account(id=" + id + ")";
    }

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof Account)) return false;
        return Objects.equals(id, ((Account) o).id);
    }

    @Override
    public int hashCode() {
        return Objects.hash(id);
    }
}
`
	res := LombokifyFile(src, Options{Config: config.DefaultEffectiveConfig()})
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	// Must NOT collapse JPA @Entity to @Data!
	if strings.Contains(res.NewText, "@Data") {
		t.Fatalf("must not collapse JPA @Entity to @Data:\n%s", res.NewText)
	}
	// Custom getEmail logic must be preserved!
	if !strings.Contains(res.NewText, "email.toLowerCase()") {
		t.Fatalf("custom getter logic was wrongly removed:\n%s", res.NewText)
	}
	// Trivial setters should become class-level @Setter, partial getter on id gets field-level @Getter.
	if !strings.Contains(res.NewText, "@Setter") || !strings.Contains(res.NewText, "@Getter") {
		t.Fatalf("expected @Getter and @Setter:\n%s", res.NewText)
	}
}

func TestLombokifySpringServiceRequiredArgsConstructor(t *testing.T) {
	src := `package com.acme;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

public class OrderService {
    private static final Logger log = LoggerFactory.getLogger("orders");
    private final OrderRepo repo;
    private final PaymentClient client;

    public OrderService(OrderRepo repo, PaymentClient client) {
        this.repo = repo;
        this.client = client;
    }
}
`
	res := LombokifyFile(src, Options{Config: config.DefaultEffectiveConfig()})
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"import lombok.RequiredArgsConstructor;",
		"import lombok.extern.slf4j.Slf4j;",
		`@Slf4j(topic = "orders")`,
		"@RequiredArgsConstructor",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}
	if strings.Contains(res.NewText, "public OrderService(") {
		t.Fatalf("constructor was not removed:\n%s", res.NewText)
	}
}

func TestLombokifyPreservesCustomToStringEqualsAndSkipsJPAEntityMethods(t *testing.T) {
	// Custom redacting toString() and business-key equals/hashCode must NOT be converted!
	src := `package com.acme;

import java.util.Objects;

public class Credential {
    private Long id;
    private String username;
    private String password;

    @Override
    public String toString() {
        return "Credential(id=" + id + ", username=" + username + ", password=***REDACTED***)";
    }

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof Credential)) return false;
        Credential other = (Credential) o;
        return id != null && Objects.equals(id, other.id);
    }

    @Override
    public int hashCode() {
        return getClass().hashCode();
    }
}
`
	res := LombokifyFile(src, Options{Config: config.DefaultEffectiveConfig()})
	if res.Changed {
		t.Fatalf("custom redacting toString / business-key equals should NOT be refactored:\n%s", res.NewText)
	}

	// Custom equalsIgnoreCase must NOT be converted!
	ciSrc := `package com.acme;

import java.util.Objects;

public class Tag {
    private String code;

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof Tag)) return false;
        Tag other = (Tag) o;
        return code != null && code.equalsIgnoreCase(other.code);
    }

    @Override
    public int hashCode() {
        return Objects.hash(code.toLowerCase());
    }
}
`
	if resCI := LombokifyFile(ciSrc, Options{Config: config.DefaultEffectiveConfig()}); resCI.Changed {
		t.Fatalf("equalsIgnoreCase should NOT be refactored:\n%s", resCI.NewText)
	}

	// JPA @Entity must NOT get bare @ToString or @EqualsAndHashCode!
	jpaSrc := `package com.acme;

import jakarta.persistence.Entity;
import java.util.Objects;

@Entity
public class UserEntity {
    private Long id;

    @Override
    public String toString() {
        return "UserEntity(id=" + id + ")";
    }

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof UserEntity)) return false;
        UserEntity other = (UserEntity) o;
        return Objects.equals(id, other.id);
    }

    @Override
    public int hashCode() {
        return Objects.hash(id);
    }
}
`
	if resJPA := LombokifyFile(jpaSrc, Options{Config: config.DefaultEffectiveConfig()}); resJPA.Changed {
		t.Fatalf("JPA @Entity must not get bare @ToString/@EqualsAndHashCode:\n%s", resJPA.NewText)
	}
}

func TestLombokifyMultiClassImportsMultiDeclarAndNonSelfLogger(t *testing.T) {
	// Sibling class A has only getters (@Getter); class B collapses to @Data -> import lombok.Getter MUST remain!
	src := `package com.acme;

import java.util.Objects;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

public class Outer {
    private static final Logger log = LoggerFactory.getLogger(OtherClass.class);
    private int a, b;

    public int getA() {
        return a;
    }

    public static class ReadOnly {
        private String label;

        public String getLabel() {
            return label;
        }
    }

    public static class FullPojo {
        private String x;

        public String getX() { return x; }
        public void setX(String x) { this.x = x; }
        @Override
        public String toString() { return "FullPojo(x=" + x + ")"; }
        @Override
        public boolean equals(Object o) {
            if (this == o) return true;
            if (!(o instanceof FullPojo)) return false;
            FullPojo other = (FullPojo) o;
            return Objects.equals(x, other.x);
        }
        @Override
        public int hashCode() { return Objects.hash(x); }
    }
}
`
	res := LombokifyFile(src, Options{Config: config.DefaultEffectiveConfig()})
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	// Non-self logger LoggerFactory.getLogger(OtherClass.class) MUST NOT become @Slf4j!
	if strings.Contains(res.NewText, "@Slf4j") || !strings.Contains(res.NewText, "LoggerFactory.getLogger(OtherClass.class)") {
		t.Fatalf("non-self logger was wrongly converted:\n%s", res.NewText)
	}
	// MultiDeclar `private int a, b;` partial getter must be skipped (no @Getter on `int a, b;` line).
	if !strings.Contains(res.NewText, "public int getA()") {
		t.Fatalf("MultiDeclar partial getter should have been skipped:\n%s", res.NewText)
	}
	// Both lombok.Getter (for ReadOnly) and lombok.Data (for FullPojo) MUST be imported!
	if !strings.Contains(res.NewText, "import lombok.Getter;") || !strings.Contains(res.NewText, "import lombok.Data;") {
		t.Fatalf("sibling class import lombok.Getter was wrongly stripped:\n%s", res.NewText)
	}
}
