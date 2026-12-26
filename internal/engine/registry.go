package engine

func AutoTuneSpecOf(idOrAlias string) (AutoTuneSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return AutoTuneSpec{}, false
	}
	p, ok := As[AutoTuneSpecProvider](d)
	if !ok {
		return AutoTuneSpec{}, false
	}
	return p.AutoTuneSpec(), true
}
