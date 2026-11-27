# Appendix: Developer Function-Level Microbenchmarks

This record originates from the `41838e6` workspace, Apple M2, 16 GiB, macOS arm64, Go 1.25.10. Below are the commands and raw outputs from five offline measurement rounds, provided for isolating parsing, caching, and cost estimation overheads. For public API performance, refer to the [Release Benchmark Report](../08-benchmark.md).

### 1. `make benchmark`

```text
go test ./pkg/mysql/parser ./pkg/mysql/db -run '^$' -bench 'Benchmark(ConvertComplexSelect|TableInfoLayeredCacheGetWithSamples)$' -benchmem -count=5
goos: darwin
goarch: arm64
pkg: git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser
cpu: Apple M2
BenchmarkConvertComplexSelect-8   	  149038	      8498 ns/op	   17744 B/op	     207 allocs/op
BenchmarkConvertComplexSelect-8   	  146490	      8737 ns/op	   17744 B/op	     207 allocs/op
BenchmarkConvertComplexSelect-8   	  139180	      9139 ns/op	   17744 B/op	     207 allocs/op
BenchmarkConvertComplexSelect-8   	  113082	      8994 ns/op	   17744 B/op	     207 allocs/op
BenchmarkConvertComplexSelect-8   	  127407	      8841 ns/op	   17744 B/op	     207 allocs/op
PASS
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser	8.187s
goos: darwin
goarch: arm64
pkg: git.imgo.tv/ft/sql-gunyu/pkg/mysql/db
cpu: Apple M2
BenchmarkTableInfoLayeredCacheGetWithSamples-8   	  537882	      2657 ns/op	    4472 B/op	      52 allocs/op
BenchmarkTableInfoLayeredCacheGetWithSamples-8   	  480000	      2486 ns/op	    4472 B/op	      52 allocs/op
BenchmarkTableInfoLayeredCacheGetWithSamples-8   	  462037	      3257 ns/op	    4472 B/op	      52 allocs/op
BenchmarkTableInfoLayeredCacheGetWithSamples-8   	  505716	      2485 ns/op	    4472 B/op	      52 allocs/op
BenchmarkTableInfoLayeredCacheGetWithSamples-8   	  507973	      2455 ns/op	    4472 B/op	      52 allocs/op
PASS
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/db	6.782s
go test ./pkg/postgresql/parser -run '^$' -bench '^BenchmarkParsePostgreSQLComplexSelect$' -benchmem -count=5
goos: darwin
goarch: arm64
pkg: git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser
cpu: Apple M2
BenchmarkParsePostgreSQLComplexSelect-8   	     963	   1275590 ns/op	  128369 B/op	    1231 allocs/op
BenchmarkParsePostgreSQLComplexSelect-8   	     979	   1285105 ns/op	  128344 B/op	    1231 allocs/op
BenchmarkParsePostgreSQLComplexSelect-8   	     975	   1246625 ns/op	  128346 B/op	    1231 allocs/op
BenchmarkParsePostgreSQLComplexSelect-8   	     984	   1243654 ns/op	  128355 B/op	    1231 allocs/op
BenchmarkParsePostgreSQLComplexSelect-8   	    1012	   1225582 ns/op	  128352 B/op	    1231 allocs/op
PASS
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser	6.805s
```

### 2. MySQL Sampled Index Prefix Estimation Benchmark

```text
go test ./pkg/mysql/db -run '^$' -bench '^BenchmarkSampledIndexPrefixes(ByEvidence|BlockSample)$' -benchmem -count=5
goos: darwin
goarch: arm64
pkg: git.imgo.tv/ft/sql-gunyu/pkg/mysql/db
cpu: Apple M2
BenchmarkSampledIndexPrefixesByEvidence/two_columns/no_anchor-8         	   23642	     54690 ns/op	       143.0 joint-NDV	   10056 B/op	     215 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/no_anchor-8         	   22898	     52321 ns/op	       143.0 joint-NDV	   10056 B/op	     215 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/no_anchor-8         	   23432	     51046 ns/op	       143.0 joint-NDV	   10056 B/op	     215 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/no_anchor-8         	   22904	     51235 ns/op	       143.0 joint-NDV	   10056 B/op	     215 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/no_anchor-8         	   23479	     52104 ns/op	       143.0 joint-NDV	   10056 B/op	     215 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/one_anchor-8        	   16507	     75886 ns/op	       100.0 joint-NDV	   21152 B/op	     428 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/one_anchor-8        	   16069	     75960 ns/op	       100.0 joint-NDV	   21152 B/op	     428 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/one_anchor-8        	   16795	     76295 ns/op	       100.0 joint-NDV	   21152 B/op	     428 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/one_anchor-8        	   15897	     77545 ns/op	       100.0 joint-NDV	   21152 B/op	     428 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/one_anchor-8        	   16578	     98601 ns/op	       100.0 joint-NDV	   21152 B/op	     428 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/two_anchors-8       	   10000	    130655 ns/op	       100.0 joint-NDV	   32280 B/op	     641 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/two_anchors-8       	   12970	     98534 ns/op	       100.0 joint-NDV	   32280 B/op	     641 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/two_anchors-8       	   13012	     93703 ns/op	       100.0 joint-NDV	   32280 B/op	     641 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/two_anchors-8       	   12837	     93973 ns/op	       100.0 joint-NDV	   32280 B/op	     641 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/two_columns/two_anchors-8       	   12772	     95132 ns/op	       100.0 joint-NDV	   32280 B/op	     641 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/four_anchors-8     	    3062	    431821 ns/op	       100.0 joint-NDV	  135057 B/op	    2561 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/four_anchors-8     	    3037	    419323 ns/op	       100.0 joint-NDV	  135058 B/op	    2561 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/four_anchors-8     	    3060	    409469 ns/op	       100.0 joint-NDV	  135057 B/op	    2561 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/four_anchors-8     	    2820	    409091 ns/op	       100.0 joint-NDV	  135057 B/op	    2561 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/four_anchors-8     	    2913	    401221 ns/op	       100.0 joint-NDV	  135058 B/op	    2561 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/two_anchors_partial_projection-8         	    1890	    666421 ns/op	       134.0 joint-NDV	  308045 B/op	    5519 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/two_anchors_partial_projection-8         	    1971	    621919 ns/op	       134.0 joint-NDV	  308047 B/op	    5519 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/two_anchors_partial_projection-8         	    2020	    607035 ns/op	       134.0 joint-NDV	  308045 B/op	    5519 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/two_anchors_partial_projection-8         	    1863	    651845 ns/op	       134.0 joint-NDV	  308045 B/op	    5519 allocs/op
BenchmarkSampledIndexPrefixesByEvidence/four_columns/two_anchors_partial_projection-8         	    2013	    761588 ns/op	       134.0 joint-NDV	  308045 B/op	    5519 allocs/op
BenchmarkSampledIndexPrefixesBlockSample-8                                                    	     204	   5799297 ns/op	    144368 joint-NDV	 4791600 B/op	   72664 allocs/op
BenchmarkSampledIndexPrefixesBlockSample-8                                                    	     217	   6688613 ns/op	    144368 joint-NDV	 4791597 B/op	   72664 allocs/op
BenchmarkSampledIndexPrefixesBlockSample-8                                                    	     217	   5400753 ns/op	    144368 joint-NDV	 4791595 B/op	   72664 allocs/op
BenchmarkSampledIndexPrefixesBlockSample-8                                                    	     211	   5106955 ns/op	    144368 joint-NDV	 4791601 B/op	   72664 allocs/op
BenchmarkSampledIndexPrefixesBlockSample-8                                                    	     241	   5154844 ns/op	    144368 joint-NDV	 4791622 B/op	   72664 allocs/op
PASS
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/db	52.177s
```

### 3. MySQL Positive `IN` Benchmark

```text
go test ./pkg/mysql/cost -run '^$' -bench '^BenchmarkPositiveInCost$' -benchmem -count=5
goos: darwin
goarch: arm64
pkg: git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost
cpu: Apple M2
BenchmarkPositiveInCost/4-8 	 3471942	       316.2 ns/op	     248 B/op	       7 allocs/op
BenchmarkPositiveInCost/4-8 	 3706314	       335.0 ns/op	     248 B/op	       7 allocs/op
BenchmarkPositiveInCost/4-8 	 3978256	       300.4 ns/op	     248 B/op	       7 allocs/op
BenchmarkPositiveInCost/4-8 	 3930666	       302.2 ns/op	     248 B/op	       7 allocs/op
BenchmarkPositiveInCost/4-8 	 3925981	       313.5 ns/op	     248 B/op	       7 allocs/op
BenchmarkPositiveInCost/128-8         	  606183	      2094 ns/op	    2472 B/op	       7 allocs/op
BenchmarkPositiveInCost/128-8         	  621300	      1948 ns/op	    2472 B/op	       7 allocs/op
BenchmarkPositiveInCost/128-8         	  629218	      1969 ns/op	    2472 B/op	       7 allocs/op
BenchmarkPositiveInCost/128-8         	  619549	      1944 ns/op	    2472 B/op	       7 allocs/op
BenchmarkPositiveInCost/128-8         	  627805	      1955 ns/op	    2472 B/op	       7 allocs/op
PASS
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost	14.857s
```
