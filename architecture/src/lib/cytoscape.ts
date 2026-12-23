// Cytoscape with the ELK layered layout registered once. ELK places nodes in
// columns along the direction of flow and understands zones (compound nodes),
// so a view is laid out from its data with no hand-placed coordinates.
import cytoscape from 'cytoscape'
import elk from 'cytoscape-elk'

cytoscape.use(elk)

export { cytoscape }
