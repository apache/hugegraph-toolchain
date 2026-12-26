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
	"encoding/json"
	"fmt"
	"io"
)

// Preserve the v1 controller's Mulberry32 stream and its single draw per case/block.
func fixtureDraw(seed *uint32) uint32 {
	*seed += 0x6d2b79f5
	value := (*seed ^ (*seed >> 15)) * (1 | *seed)
	value = (value + (value^(value>>7))*(61|value)) ^ value
	return value ^ (value >> 14)
}

type fixtureCell struct {
	RunID   string `json:"runId"`
	Case    int    `json:"case"`
	Variant int    `json:"variant"`
	Block   int    `json:"block"`
	Seed    uint64 `json:"seed"`
}

// Only send indices. User-supplied case and variant configs stay in the adapter
// and keep their original JSON representation in the execution request.
func fixtureSchedule(r io.Reader, w io.Writer) error {
	var plan struct {
		Seed          uint32
		Cases, Blocks int
	}
	if err := json.NewDecoder(r).Decode(&plan); err != nil {
		return err
	}
	if plan.Cases < 1 || plan.Cases > 32 || plan.Blocks < 1 || plan.Blocks > 20 {
		return fmt.Errorf("invalid v1 fixture dimensions")
	}
	return json.NewEncoder(w).Encode(fixtureCells(plan.Seed, plan.Cases, plan.Blocks))
}

func fixtureCells(initialSeed uint32, cases, blocks int) []fixtureCell {
	cells := make([]fixtureCell, 0, cases*blocks*2)
	seed := initialSeed
	for block := 0; block < blocks; block++ {
		for c := 0; c < cases; c++ {
			first := 0
			if fixtureDraw(&seed) >= 1<<31 {
				first = 1
			}
			for _, variant := range [2]int{first, 1 - first} {
				cells = append(cells, fixtureCell{fmt.Sprintf("r%04d", len(cells)+1), c, variant, block, uint64(initialSeed) + uint64(block)})
			}
		}
	}
	return cells
}
