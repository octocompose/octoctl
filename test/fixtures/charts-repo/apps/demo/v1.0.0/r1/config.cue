package demo

values: {
	public_uri: string & =~"^https?://"
	port: *8080 | int & >0 & <=65535
}
