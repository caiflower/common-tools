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

package v1

import (
	"testing"

	"github.com/caiflower/common-tools/pkg/basic"
	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoveRevokedPartitionQueues(t *testing.T) {
	topic := "topic"
	client := &KafkaClient{}
	for partition := int32(0); partition < 2; partition++ {
		queue := basic.NewSafeRingQueue(2)
		require.NoError(t, queue.Enqueue(&msgItem{msg: &kafka.Message{}}))
		client.msgQueue.Store(
			getTopicPartitionKey(&kafka.TopicPartition{Topic: &topic, Partition: partition}),
			queue,
		)
	}

	client.removeRevokedPartitionQueues([]kafka.TopicPartition{
		{Topic: &topic, Partition: 0},
	})

	_, revokedExists := client.msgQueue.Load("topic-0")
	_, retainedExists := client.msgQueue.Load("topic-1")
	assert.False(t, revokedExists, "revoked partition queue must be removed")
	assert.True(t, retainedExists, "retained partition queue must remain")
}
