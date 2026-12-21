package javaparser

import "testing"

func TestParseJavaMyBatisPlusAndAnnotations(t *testing.T) {
	src := `package com.example.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.example.entity.Order;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;
import org.apache.ibatis.annotations.SelectProvider;
import java.util.List;

@Mapper
public interface OrderMapper extends BaseMapper<Order> {
    List<Order> selectRecentOrders(@Param("userId") Long userId, String status);

    @Select("SELECT * FROM t_order WHERE id = #{id}")
    Order findByIdInline(@Param("id") Long id);

    @SelectProvider(type = OrderSqlProvider.class, method = "buildSql")
    List<Order> findViaProvider(String keyword);

    default int countDefault() {
        return 0;
    }

    static String helper() {
        return "ok";
    }
}
`
	jf := Parse("src/main/java/com/example/mapper/OrderMapper.java", src)
	if jf.Package != "com.example.mapper" {
		t.Fatalf("package = %q", jf.Package)
	}
	if len(jf.Types) != 1 {
		t.Fatalf("types count = %d, want 1", len(jf.Types))
	}
	jt := jf.Types[0]
	if jt.FQN != "com.example.mapper.OrderMapper" || jt.Kind != "interface" {
		t.Fatalf("unexpected type: %+v", jt)
	}
	if !jt.HasMapperAnno || !jt.ExtendsBaseMP || jt.EntityType != "Order" || jt.EntityTypeFQN != "com.example.entity.Order" {
		t.Fatalf("unexpected MP metadata: mapper=%v baseMP=%v entity=%q fqn=%q", jt.HasMapperAnno, jt.ExtendsBaseMP, jt.EntityType, jt.EntityTypeFQN)
	}
	if len(jt.Methods) != 5 {
		t.Fatalf("methods count = %d, want 5", len(jt.Methods))
	}

	m0 := jt.Methods[0]
	if m0.Name != "selectRecentOrders" || !m0.RequiresXMLStatement() || m0.ReturnInnerType != "Order" {
		t.Fatalf("m0 unexpected: %+v", m0)
	}
	if len(m0.Params) != 2 || !m0.Params[0].HasParamAnnotation || m0.Params[0].ParamAlias != "userId" || m0.Params[1].HasParamAnnotation {
		t.Fatalf("m0 params unexpected: %+v", m0.Params)
	}

	if jt.Methods[1].RequiresXMLStatement() || !jt.Methods[1].HasAnnotationSQL {
		t.Fatalf("expected @Select method to be exempt from XML: %+v", jt.Methods[1])
	}
	if jt.Methods[2].RequiresXMLStatement() || !jt.Methods[2].HasProviderSQL {
		t.Fatalf("expected @SelectProvider method to be exempt from XML: %+v", jt.Methods[2])
	}
	if jt.Methods[3].RequiresXMLStatement() || !jt.Methods[3].IsDefault || !jt.Methods[3].HasBody {
		t.Fatalf("expected default method to be exempt: %+v", jt.Methods[3])
	}
	if jt.Methods[4].RequiresXMLStatement() || !jt.Methods[4].IsStatic {
		t.Fatalf("expected static method to be exempt: %+v", jt.Methods[4])
	}
}

func TestParseJavaEntityServiceAndMP2(t *testing.T) {
	entitySrc := `package com.example.entity;

import com.baomidou.mybatisplus.annotation.TableField;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;
import lombok.Data;
import org.apache.ibatis.type.Alias;

@Data
@Alias("orderItem")
@TableName("t_order")
public class Order {
    @TableId("order_id")
    private Long id;
    @TableField("order_no")
    private String orderNo;
    @TableField(exist = false)
    private String transientNote;
}
`
	jf := Parse("src/main/java/com/example/entity/Order.java", entitySrc)
	if len(jf.Types) != 1 {
		t.Fatalf("expected 1 entity type, got %d", len(jf.Types))
	}
	ent := jf.Types[0]
	if !ent.HasLombok || ent.Alias != "orderItem" || ent.TableName != "t_order" {
		t.Fatalf("entity annotations unexpected: lombok=%v alias=%q table=%q", ent.HasLombok, ent.Alias, ent.TableName)
	}
	if len(ent.Fields) != 3 || ent.Fields[0].ColumnName != "order_id" || !ent.Fields[0].IsTableID || ent.Fields[1].ColumnName != "order_no" || ent.Fields[2].Exist {
		t.Fatalf("entity fields unexpected: %+v", ent.Fields)
	}

	serviceSrc := `package com.example.service;

import com.baomidou.mybatisplus.extension.service.impl.ServiceImpl;
import com.example.entity.Order;
import com.example.mapper.OrderMapper;
import org.springframework.beans.factory.annotation.Autowired;

public class OrderServiceImpl extends ServiceImpl<OrderMapper, Order> {
    @Autowired
    private OrderMapper orderMapper;
}
`
	sf := Parse("src/main/java/com/example/service/OrderServiceImpl.java", serviceSrc)
	st := sf.Types[0]
	if !st.ExtendsSvcImpl || st.MapperType != "OrderMapper" || st.EntityType != "Order" {
		t.Fatalf("ServiceImpl parsing failed: %+v", st)
	}
	if len(st.Injections) != 1 || st.Injections[0].FieldTypeFQN != "com.example.mapper.OrderMapper" {
		t.Fatalf("Autowired injection parsing failed: %+v", st.Injections)
	}
}

func TestParseKotlinMapperAndEntity(t *testing.T) {
	ktMapper := `package com.example.mapper

import com.baomidou.mybatisplus.core.mapper.BaseMapper
import com.example.entity.User
import org.apache.ibatis.annotations.Mapper
import org.apache.ibatis.annotations.Param

@Mapper
interface UserMapper : BaseMapper<User> {
    fun findByEmail(@Param("email") email: String): User?
}
`
	jf := Parse("src/main/kotlin/com/example/mapper/UserMapper.kt", ktMapper)
	if jf.Language != "kotlin" || len(jf.Types) != 1 {
		t.Fatalf("kotlin parse failed: %+v", jf)
	}
	jt := jf.Types[0]
	if jt.Kind != "interface" || !jt.HasMapperAnno || !jt.ExtendsBaseMP || jt.EntityType != "User" {
		t.Fatalf("kotlin mapper metadata unexpected: %+v", jt)
	}
	if len(jt.Methods) != 1 || jt.Methods[0].Name != "findByEmail" || !jt.Methods[0].RequiresXMLStatement() {
		t.Fatalf("kotlin method unexpected: %+v", jt.Methods)
	}
	if len(jt.Methods[0].Params) != 1 || jt.Methods[0].Params[0].EffectiveName() != "email" {
		t.Fatalf("kotlin param unexpected: %+v", jt.Methods[0].Params)
	}

	ktEntity := `package com.example.entity

data class User(val id: Long, val email: String)
`
	ef := Parse("src/main/kotlin/com/example/entity/User.kt", ktEntity)
	if len(ef.Types) != 1 || len(ef.Types[0].Fields) != 2 {
		t.Fatalf("kotlin data class fields unexpected: %+v", ef.Types)
	}
}
