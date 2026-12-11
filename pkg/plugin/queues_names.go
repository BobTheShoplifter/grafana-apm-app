package plugin

import (
	"regexp"
	"strings"
)

// Naming the queues: which destination a producer or consumer span is about. OpenTelemetry
// names messaging spans "{operation} {destination}" (semantic conventions 1.24 on) or
// "{destination} {operation}" (before, and what amqplib and many other instrumentations still
// emit), and puts the destination in messaging.destination.name. Span metrics rarely carry
// that attribute, so the span name is the usual source.

const (
	// queueKindQueue is where consumers read: a queue, a topic, a stream.
	queueKindQueue = "queue"
	// queueKindExchange is what a RabbitMQ producer names: the exchange it publishes to, which
	// routes to queues. The exchange that routes by routing key is "<default>".
	queueKindExchange = "exchange"

	queueRoleProducer = "producer"
	queueRoleConsumer = "consumer"

	systemRabbitMQ = "rabbitmq"
)

// messagingOperations are the operation words of messaging span names, in any semantic
// conventions version.
var messagingOperations = map[string]bool{
	"publish": true, "send": true, "create": true,
	"receive": true, "process": true, "deliver": true, "settle": true,
}

// splitMessagingSpanName splits a messaging span name into its operation word (lower case) and
// the destination it names, both "" when the name has no operation word at either end. Pure.
func splitMessagingSpanName(name string) (operation, destination string) {
	name = strings.TrimSpace(name)
	if i := strings.IndexByte(name, ' '); i > 0 {
		op := strings.ToLower(name[:i])
		if rest := strings.TrimSpace(name[i+1:]); rest != "" && messagingOperations[op] {
			return op, rest
		}
	}
	if i := strings.LastIndexByte(name, ' '); i > 0 {
		op := strings.ToLower(name[i+1:])
		if head := strings.TrimSpace(name[:i]); head != "" && messagingOperations[op] {
			return op, head
		}
	}
	return "", ""
}

// destinationFromSpanName is the destination a messaging span name names, "" when the name has
// no operation word at either end. Pure.
func destinationFromSpanName(name string) string {
	_, destination := splitMessagingSpanName(name)
	return destination
}

// operationFromSpanName is the operation word of a messaging span name ("process" for
// "orders process" and "process orders"), "" when it has none. Pure.
func operationFromSpanName(name string) string {
	operation, _ := splitMessagingSpanName(name)
	return operation
}

// queueDestination is the destination of a producer or consumer span: its
// messaging.destination.name when it has one, else what its span name names, else the span name
// itself. A RabbitMQ consumer is the exception: its span name names the queue it reads, while
// the attribute names the exchange the message came through. Pure.
func queueDestination(system, role, attr, spanName string) string {
	attr = strings.TrimSpace(attr)
	fromName := destinationFromSpanName(spanName)
	if system == systemRabbitMQ && role == queueRoleConsumer && fromName != "" {
		return fromName
	}
	if attr != "" {
		return attr
	}
	if fromName != "" {
		return fromName
	}
	return strings.TrimSpace(spanName)
}

// queueKindOf is what a destination is: a RabbitMQ producer names an exchange, everything else
// a queue (or topic). Kafka, SQS and the like name the same destination on both sides, so their
// producers and consumers meet in one row. Pure.
func queueKindOf(system, role string) string {
	if system == systemRabbitMQ && role == queueRoleProducer {
		return queueKindExchange
	}
	return queueKindQueue
}

// queueKey identifies a row of the Queues page.
type queueKey struct {
	system, name, kind string
}

func (k queueKey) String() string { return k.system + "\x00" + k.kind + "\x00" + k.name }

// promMatchers validates the PromQL label matchers of a queueBrokerSelectors entry, such as
// `cluster="prod-eu", namespace=~"rabbit.*"`.
var promMatchers = regexp.MustCompile(`^\s*[a-zA-Z_][a-zA-Z0-9_]*\s*(=~|!~|!=|=)\s*"(?:[^"\\]|\\.)*"\s*(,\s*[a-zA-Z_][a-zA-Z0-9_]*\s*(=~|!~|!=|=)\s*"(?:[^"\\]|\\.)*"\s*)*,?\s*$`)

// validBrokerMatchers says whether s is a list of label matchers that is safe to put between
// braces. Pure.
func validBrokerMatchers(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1024 && promMatchers.MatchString(s)
}
