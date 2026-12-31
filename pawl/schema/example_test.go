package schema_test

import (
	"fmt"

	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

func ExampleOf() {
	type Trip struct {
		City string `json:"city" enum:"Oslo,Rome"`
		Days int    `json:"days" min:"1" max:"14" doc:"How long"`
	}
	s, _ := schema.Of[Trip]()
	fmt.Println(s.Check([]byte(`{"city": "Oslo", "days": 3}`)))
	fmt.Println(s.Check([]byte(`{"city": "Oslo", "days": 30}`)))
	// Output:
	// <nil>
	// days: has to be at most 14
}
