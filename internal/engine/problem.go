// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"fmt"
	"strings"
)

// Problem explains in plain words why a job stopped. The headline names what
// was left alone and only contains system names, so it may go to external
// notification services. Reasons can quote adapter errors: redact them, and
// strip network addresses before they leave the controller.
func (j *Job) Problem() (headline string, reasons []string) {
	verb := "shut down"
	kind := "Shutdown"
	if j.Kind == "startup" {
		verb, kind = "started", "Startup"
	}
	var causes, waiting []string
	for _, s := range j.Steps {
		if s.State != StepBlocked && s.State != StepFailed && s.State != StepUnknown {
			continue
		}
		if s.BlockedBy != "" {
			waiting = append(waiting, s.Name)
			if strings.HasPrefix(s.LastError, keptOn) {
				reasons = append(reasons, s.Name+" was "+s.LastError+".")
			}
			continue
		}
		causes = append(causes, s.Name)
		why := s.LastError
		if why == "" {
			why = "could not be " + verb
		}
		reasons = append(reasons, s.Name+": "+strings.TrimRight(why, ". ")+".")
	}
	switch {
	case len(causes) == 0 && len(waiting) == 0:
		return "", nil
	case len(waiting) == 0:
		return fmt.Sprintf("%s incomplete. Could not confirm %s %s.", kind, nameList(causes), verb), reasons
	case len(causes) == 0:
		return fmt.Sprintf("%s incomplete. Not %s: %s.", kind, verb, nameList(waiting)), reasons
	}
	return fmt.Sprintf("%s incomplete. Not %s: %s. Held up by %s.", kind, verb, nameList(waiting), nameList(causes)), reasons
}

func nameList(names []string) string {
	const most = 4
	if len(names) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:most-1], ", "), len(names)-most+1)
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
