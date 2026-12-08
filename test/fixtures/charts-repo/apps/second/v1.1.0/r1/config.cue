package second

values: {
	prefix: *"second_" | string
	port:   *8081 | int & >0 & <=65535
}
