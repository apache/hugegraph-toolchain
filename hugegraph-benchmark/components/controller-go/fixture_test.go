// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFixtureScheduleV1(t *testing.T) {
	// Known v1 order at the default seed and both boundaries of the original uint32 PRNG.
	for seed, order := range map[uint32]string{0: "AAAAABBBABAABABB", 3346: "AAABABABABAAABBA", 0xffffffff: "BABBBBBAABBAABAB"} {
		in := fmt.Sprintf(`{"seed":%d,"blocks":20,"cases":32}`, seed)
		var out bytes.Buffer
		if err := fixtureSchedule(strings.NewReader(in), &out); err != nil {
			t.Fatal(err)
		}
		var cells []fixtureCell
		if err := json.Unmarshal(out.Bytes(), &cells); err != nil {
			t.Fatal(err)
		}
		if len(cells) != 1280 {
			t.Fatalf("seed %d: got %d cells", seed, len(cells))
		}
		for i, cell := range cells {
			block, c := i/64, (i/2)%32
			if cell.Block != block || cell.Seed != uint64(seed)+uint64(block) || cell.Case != c ||
				cell.RunID != fmt.Sprintf("r%04d", i+1) || cell.Variant < 0 || cell.Variant > 1 {
				t.Fatalf("seed %d, index %d: %+v", seed, i, cell)
			}
			if i%2 == 0 {
				if cells[i+1].Variant != 1-cell.Variant || (i/2 < len(order) && int(order[i/2]-'A') != cell.Variant) {
					t.Fatalf("seed %d: wrong pair order at %d", seed, i)
				}
			}
		}
	}
}
