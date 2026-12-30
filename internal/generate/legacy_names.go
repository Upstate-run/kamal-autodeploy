package generate

// Names used by workflows pinned before v1.2.5.
//
// The pinned tool compares the workflow file with its own rendering and refuses to deploy
// when they differ, so those pins must keep rendering exactly these. This is the only place
// they are written, and the publish guard allows these exact lines only.
var namesBeforeV125 = shellNames{
	dir:          "kad_dir",
	start:        "kad_start",
	status:       "kad_status",
	poll:         "kad_i",
	finalDir:     "kad_d",
	finalPrefix:  "kad_p",
	tempPrefix:   "kad-",
	missingInput: "/nonexistent-kad-dir",
}
