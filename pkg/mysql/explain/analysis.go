package explain

func Analyze(table *SQLAbstractTable) {

}

func analyzeTableAccessIndex(table *ExplainTableAccess) {
	if table.AccessIsAll() { // table scan
		if table.NoPossibleIndex() {

		} else {
			// Index is not suitable, or some OR conditions have no index
		}
	} else if table.AccessIsIndex() {
		// full scan index

	}

}
