package cost

const (

	// defaultMemoryBufferSize80 - 默认内存缓冲区大小
	// MySQL: memory_buf_size = 100MB (handler.cc)
	defaultMemoryBufferSize80 = 100 * 1024 * 1024

	// defaultSortBufferSize80 - 排序缓冲区默认大小
	// MySQL: sort_buffer_size = 256KB (default)
	defaultSortBufferSize80 = 256 * 1024

	// estimatedSortRowSize80 - 排序时每行的估计字节数（排序键 + rowid）
	// 自定义值，MySQL 无直接对应常量
	estimatedSortRowSize80 = 100

	// DefaultSortBufferRows80 - 排序缓冲区可容纳的默认行数
	defaultSortBufferRows80 = defaultSortBufferSize80 / estimatedSortRowSize80
)

// =============================================================================
// Condition Filtering Constants (sql/item.h)
// =============================================================================
// 当优化器无法从统计信息估算选择性时使用的默认过滤效果
// 参考: https://dev.mysql.com/doc/refman/8.0/en/condition-filtering.html
// =============================================================================

const (
	// COND_FILTER_ALLPASS - 总是满足的谓词
	// MySQL: COND_FILTER_ALLPASS = 1.0f
	COND_FILTER_ALLPASS = 1.0

	// COND_FILTER_EQUALITY - 等值条件的过滤效果: col1 = col2
	// MySQL: COND_FILTER_EQUALITY = 0.1f
	// 含义: 等值条件预计过滤掉 90% 的行
	COND_FILTER_EQUALITY = 0.1

	// COND_FILTER_INEQUALITY - 不等条件的过滤效果: col1 > col2
	// MySQL: COND_FILTER_INEQUALITY = 0.3333f (即 1/3)
	// 含义: 不等条件预计保留 1/3 的行
	COND_FILTER_INEQUALITY = 0.3333

	// COND_FILTER_BETWEEN - BETWEEN 条件的过滤效果: col1 BETWEEN a AND b
	// MySQL: COND_FILTER_BETWEEN = 0.1111f (即 1/9)
	// 含义: BETWEEN 条件预计保留 1/9 的行
	COND_FILTER_BETWEEN = 0.1111

	// IN_MAX_FILTER - IN 谓词的最大过滤效果上限
	// MySQL: MIN(#items * SEL(=), 0.5) 中的 0.5
	// 参考 WL#6635: IN (list) 的选择性公式
	IN_MAX_FILTER = 0.5

	// defaultInListSize - SQL 指纹中 IN 列表的启发式大小
	// SQL 指纹会将 IN (1,2,3) 参数化，无法获取实际值个数，使用此默认值
	defaultInListSize = 5
)
