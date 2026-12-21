package config

import "testing"

func TestParseYAMLPropertiesAndMyBatisConfig(t *testing.T) {
	yml := `
spring:
  application:
    name: demo
mybatis-plus:
  mapper-locations:
    - classpath*:mapper/**/*.xml
    - classpath*:ext-mapper/*.xml
  type-aliases-package: com.example.*.entity, com.example.dto
  global-config:
    db-config:
      table-prefix: t_
  configuration:
    map-underscore-to-camel-case: true
---
mybatis:
  type-aliases-package: com.example.extra
`
	cfg := ParseApplicationYAML(yml)
	if len(cfg.MapperLocations) != 2 || cfg.MapperLocations[0] != "classpath*:mapper/**/*.xml" {
		t.Fatalf("unexpected mapper-locations: %+v", cfg.MapperLocations)
	}
	if len(cfg.TypeAliasesPackages) != 3 {
		t.Fatalf("unexpected type-aliases-package: %+v", cfg.TypeAliasesPackages)
	}
	if cfg.TablePrefix != "t_" || !cfg.MapUnderscoreToCamelCase {
		t.Fatalf("unexpected mp config: prefix=%q camel=%v", cfg.TablePrefix, cfg.MapUnderscoreToCamelCase)
	}

	props := `
# Spring Boot properties
mybatis.mapper-locations=classpath:sql/*.xml
mybatis.type-aliases-package=com.acme.model
mybatis.configuration.map-underscore-to-camel-case=true
`
	pcfg := ParseApplicationProperties(props)
	if len(pcfg.MapperLocations) != 1 || pcfg.MapperLocations[0] != "classpath:sql/*.xml" {
		t.Fatalf("properties mapper-locations: %+v", pcfg.MapperLocations)
	}
	if len(pcfg.TypeAliasesPackages) != 1 || pcfg.TypeAliasesPackages[0] != "com.acme.model" || !pcfg.MapUnderscoreToCamelCase {
		t.Fatalf("properties config unexpected: %+v", pcfg)
	}

	xmlCfg := `<?xml version="1.0" encoding="UTF-8"?>
<configuration>
  <settings>
    <setting name="mapUnderscoreToCamelCase" value="true"/>
  </settings>
  <typeAliases>
    <typeAlias alias="orderVo" type="com.example.vo.OrderVO"/>
    <package name="com.example.po"/>
  </typeAliases>
  <mappers>
    <package name="com.example.mapper"/>
  </mappers>
</configuration>
`
	mcfg, ok := ParseMyBatisConfigXML(xmlCfg)
	if !ok || mcfg.ExplicitAliases["ordervo"] != "com.example.vo.OrderVO" ||
		len(mcfg.TypeAliasesPackages) != 1 || mcfg.TypeAliasesPackages[0] != "com.example.po" {
		t.Fatalf("mybatis-config.xml unexpected (must ignore <mappers><package>): ok=%v cfg=%+v", ok, mcfg)
	}
}
