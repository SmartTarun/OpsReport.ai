package cost

import (
	"encoding/json"
	"strings"
	"testing"
)

const planJSON = `{"resource_changes":[
 {"address":"aws_instance.web","mode":"managed","type":"aws_instance","change":{"actions":["update"],"before":{"instance_type":"t3.small"},"after":{"instance_type":"m5.large"}}},
 {"address":"aws_db_instance.db","mode":"managed","type":"aws_db_instance","change":{"actions":["create"],"before":null,"after":{"instance_class":"db.t3.medium","multi_az":true,"allocated_storage":100,"storage_type":"gp3"}}},
 {"address":"aws_nat_gateway.gw","mode":"managed","type":"aws_nat_gateway","change":{"actions":["delete"],"before":{},"after":null}},
 {"address":"aws_s3_bucket.b","mode":"managed","type":"aws_s3_bucket","change":{"actions":["no-op"],"before":{},"after":{}}},
 {"address":"aws_vpc.v","mode":"managed","type":"aws_vpc","change":{"actions":["no-op"],"before":{},"after":{}}},
 {"address":"aws_dynamodb_table.t","mode":"managed","type":"aws_dynamodb_table","change":{"actions":["create"],"before":null,"after":{"billing_mode":"PROVISIONED","read_capacity":10,"write_capacity":5}}},
 {"address":"aws_dynamodb_table.od","mode":"managed","type":"aws_dynamodb_table","change":{"actions":["create"],"before":null,"after":{"billing_mode":"PAY_PER_REQUEST"}}},
 {"address":"aws_mq_broker.x","mode":"managed","type":"aws_mq_broker","change":{"actions":["create"],"before":null,"after":{}}},
 {"address":"data.aws_ami.a","mode":"data","type":"aws_ami","change":{"actions":["read"]}}
]}`

func TestEstimate(t *testing.T) {
	r, err := Default().Estimate(map[string]json.RawMessage{"app": json.RawMessage(planJSON)})
	if err != nil {
		t.Fatal(err)
	}
	// before: t3.small 15.18 + nat 32.85 = 48.03
	// after: m5.large 70.08 + db (49.64*2 + 100*0.115 = 110.78) + ddb (10*0.0949 + 5*0.4745 = 3.32) = 184.18
	if r.Before != 48.03 || r.After != 184.18 || r.Delta != 136.15 {
		t.Fatalf("totals %v %v %v", r.Before, r.After, r.Delta)
	}
	if r.Lines[0].Address != "aws_db_instance.db" || r.Lines[0].Action != "create" {
		t.Fatalf("biggest change first: %+v", r.Lines[0])
	}
	if len(r.Unpriced) != 1 || r.Unpriced[0] != "aws_mq_broker" {
		t.Fatalf("unpriced %v", r.Unpriced)
	}
	if len(r.Usage) != 2 { // s3 bucket and on-demand dynamodb
		t.Fatalf("usage %+v", r.Usage)
	}
	b := Budget{MonthlyLimit: 150, MaxIncrease: 100, DenyUnpriced: true}
	v := b.Check(r)
	if len(v) != 3 || !strings.Contains(v[0], "184.18 USD exceeds") {
		t.Fatalf("violations %v", v)
	}
	if v := (Budget{MonthlyLimit: 500}).Check(r); len(v) != 0 {
		t.Fatalf("within budget: %v", v)
	}
}

func TestEstimateRejectsBadPlan(t *testing.T) {
	if _, err := Default().Estimate(map[string]json.RawMessage{"x": json.RawMessage(`{`)}); err == nil {
		t.Fatal("bad plan accepted")
	}
}

func TestCustomTable(t *testing.T) {
	tb, err := Parse([]byte(`{"currency":"EUR","resources":{"aws_instance":{"attr":"instance_type","prices":{"m5.large":60}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := tb.Estimate(map[string]json.RawMessage{"a": json.RawMessage(planJSON)})
	if r.Currency != "EUR" || r.After != 60 {
		t.Fatalf("%+v", r)
	}
}
