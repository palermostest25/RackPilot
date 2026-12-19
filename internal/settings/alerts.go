// SPDX-License-Identifier: Apache-2.0
package settings

// AlertDestination resolves the shared notification policy. A local reminder
// cannot acknowledge delivery to a schedule which requires that receipt.
func (s *Service) AlertDestination(kind string, paired, receiptRequired bool) string {
	if kind == "warning" && receiptRequired {
		return "ntfy"
	}
	dest := s.String("notify.route_" + kind)
	if dest == "app" && !paired {
		return "ntfy"
	}
	if dest == "" {
		return "ntfy"
	}
	return dest
}
