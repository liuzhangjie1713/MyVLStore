package util

import (
)

type Configs struct {
	TreeFanout   int    // fanout of BMBTree
	Fanout       int    // fanout of the MHT
	Epsilon      int    // upper error bound of the piecewise model
	DirName      string // directory name of the storage
	BaseStateNum int    // number of states in the in-memory level
	SizeRatio    int    // ratio of the number of states in between the two consecutive levels
}

func NewConfigs(treeFanout int, fanout int, epsilon int, dirName string, baseStateNum int) *Configs {
	return &Configs{
		TreeFanout:   treeFanout,
		Fanout:       fanout,
		Epsilon:      epsilon,
		DirName:      dirName,
		BaseStateNum: baseStateNum,
	}
}

