package actors

//erya:compose name=EryaCluster max_in_flight=2
//erya:member name=Space spec=contracts/actors/space/space_spec.go
//erya:member name=SpaceCatalog spec=contracts/actors/catalog/space_catalog_spec.go
//erya:member name=EventJournal spec=contracts/actors/journal/event_journal_spec.go
//erya:channel name=SpaceToJournal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch
//erya:channel name=CatalogToJournal from=SpaceCatalog to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch
//erya:channel name=SpaceToCatalog from=Space to=SpaceCatalog boundary=SPACE_TO_CATALOG method=SyncFootprint
//erya:channel name=CatalogToSpace from=SpaceCatalog to=Space boundary=CATALOG_TO_SPACE method=ReceiveProjection
//erya:channel name=HostToViaProj from=Space to=Space boundary=SYMLINK_PROJECTION method=ReceiveProjection
