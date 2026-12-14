//go:build !windows && !darwin && !hurd

package chrootarchive

import jsoniter "github.com/json-iterator/go"

var json = jsoniter.ConfigCompatibleWithStandardLibrary
