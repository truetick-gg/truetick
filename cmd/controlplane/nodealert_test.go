package main

import (
	"strings"
	"testing"
)

// The alert is read by one person, often at night, on a phone. It has to say
// which node, which direction, and what it means for customers — without
// making the reader open the box to find out which of the two it is.
func TestNodeStateAlertNamesNodeAndDirection(t *testing.T) {
	subject, body := nodeStateAlert("eu-3", "active", "down", "eu")

	if !strings.Contains(subject, "eu-3") {
		t.Errorf("subject %q does not name the node", subject)
	}
	if !strings.Contains(strings.ToLower(subject), "down") {
		t.Errorf("subject %q does not say the node went down", subject)
	}
	for _, want := range []string{"eu-3", "eu", "active", "down"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not mention %q:\n%s", want, body)
		}
	}
	// The consequence is the reason to wake up: servers on that node are
	// unreachable and stop being metered.
	if !strings.Contains(strings.ToLower(body), "unreachable") {
		t.Errorf("body does not state the customer impact:\n%s", body)
	}
}

// Recovery must be distinguishable at a glance from the outage, or the operator
// cannot tell a resolved page from a new one.
func TestNodeStateAlertMarksRecoveryDifferently(t *testing.T) {
	downSubject, _ := nodeStateAlert("eu-3", "active", "down", "eu")
	upSubject, upBody := nodeStateAlert("eu-3", "down", "active", "eu")

	if downSubject == upSubject {
		t.Fatal("recovery and outage produce the same subject — indistinguishable in Discord")
	}
	if strings.Contains(strings.ToLower(upSubject), "down") {
		t.Errorf("recovery subject %q reads as an outage", upSubject)
	}
	if !strings.Contains(strings.ToLower(upBody), "back") && !strings.Contains(strings.ToLower(upBody), "recover") {
		t.Errorf("recovery body does not read as recovery:\n%s", upBody)
	}
}

// A node with no region set must still produce a usable page rather than a
// dangling "region " with nothing after it.
func TestNodeStateAlertHandlesMissingRegion(t *testing.T) {
	_, body := nodeStateAlert("na-9", "active", "down", "")
	if strings.Contains(body, "region )") || strings.Contains(body, "region ,") {
		t.Errorf("empty region rendered as a dangling label:\n%s", body)
	}
	if !strings.Contains(body, "na-9") {
		t.Errorf("body lost the node id:\n%s", body)
	}
}
