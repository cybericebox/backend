package jobsModel

// FairplayScanArgs is the empty payload of the periodic fair play address scan.
type FairplayScanArgs struct{}

func (FairplayScanArgs) Kind() string { return "fairplay_scan" }
