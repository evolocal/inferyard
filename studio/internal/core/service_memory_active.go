package core

func (s *Service) hasStartingOrRunningServicesLocked() bool {
	for _, e := range s.services {
		if e != nil && (e.state.State == "starting" || e.state.State == "running") {
			return true
		}
	}
	return s.localOwnerHasActiveLocked()
}
