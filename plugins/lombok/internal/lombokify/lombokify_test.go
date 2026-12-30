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
