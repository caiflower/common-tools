/*
 * Copyright 2025 caiflower Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package dbv1

func SplitIndex(pageNumber, pageSize, total int) (canSplit bool, start int, end int) {
	if pageNumber <= 0 || pageSize <= 0 {
		return
	}
	start = (pageNumber - 1) * pageSize
	end = start + pageSize
	if start < total {
		if end > total {
			end = total
		}
		canSplit = true
	}
	return
}
