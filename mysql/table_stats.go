package mysql

/* 对于stats cache，可以根据NUM_ROWS, MODIFIED_COUNTER, AUTOINC来判断是否过期，
	计算其更新数值/总行数 来判断更新数据的占比。是否MySQL所有版本都有此表且有效？
NUM_ROWS 表的行数
CLUST_INDEX_SIZE 聚簇索引的大小
OTHER_INDEX_SIZE 其他索引的大小
MODIFIED_COUNTER 修改的次数，针对DELETE、UPDATE，只是缓存，会被刷掉
AUTOINC 自增列的值
REF_COUNT 引用计数
*/

/*
MariaDB [information_schema]> select * from INNODB_SYS_TABLESTATS;
+----------+----------------------------+-------------------+----------+------------------+------------------+------------------+---------+-----------+
| TABLE_ID | NAME                       | STATS_INITIALIZED | NUM_ROWS | CLUST_INDEX_SIZE | OTHER_INDEX_SIZE | MODIFIED_COUNTER | AUTOINC | REF_COUNT |
+----------+----------------------------+-------------------+----------+------------------+------------------+------------------+---------+-----------+
|       28 | test/users                 |                 1 |      116 |                1 |                5 |               54 |     147 |         1 |
+----------+----------------------------+-------------------+----------+------------------+------------------+------------------+---------+-----------+



*/
